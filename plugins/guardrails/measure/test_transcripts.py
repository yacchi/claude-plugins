import datetime
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import transcripts  # noqa: E402

SINCE = datetime.date(2026, 12, 1)
UNTIL = datetime.date(2026, 12, 1)
MIDNIGHT = datetime.datetime.combine(SINCE, datetime.time.min).timestamp()


def ts(y, m, d, H, M, S=0):
    """Local wall-clock time written as a UTC Z timestamp, so the tests hold in any TZ."""
    local = datetime.datetime(y, m, d, H, M, S)
    return local.astimezone(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S.000Z')


def user(text, stamp, **extra):
    rec = {
        "type": "user",
        "origin": {"kind": "human"},
        "cwd": "/Users/x/repo",
        "entrypoint": "cli",
        "timestamp": stamp,
        "message": {"role": "user", "content": [{"type": "text", "text": text}]},
    }
    rec.update(extra)
    return rec


def asst(stamp, text=None, tools=()):
    content = []
    if text is not None:
        content.append({"type": "text", "text": text})
    for name, inp in tools:
        content.append({"type": "tool_use", "name": name, "input": inp})
    return {
        "type": "assistant",
        "timestamp": stamp,
        "cwd": "/Users/x/repo",
        "entrypoint": "cli",
        "message": {"role": "assistant", "content": content},
    }


class Tree(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.root = self._tmp.name
        self.projects = os.path.join(self.root, 'proj')
        os.makedirs(self.projects)

    def tearDown(self):
        self._tmp.cleanup()

    def write(self, name, records, mtime=None):
        path = os.path.join(self.projects, name + '.jsonl')
        with open(path, 'w', encoding='utf-8') as f:
            for rec in records:
                line = rec if isinstance(rec, str) else json.dumps(rec, ensure_ascii=False)
                f.write(line + '\n')
        if mtime is not None:
            os.utime(path, (mtime, mtime))
        return path

    def turns(self, since=SINCE, until=UNTIL):
        return transcripts.human_turns(self.root, since, until)


class Basics(Tree):
    def test_flags_of_a_correction_and_the_last_turn_has_none(self):
        self.write('s1', [
            user("直して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。"),
            user("違う、戻して", ts(2026, 12, 1, 10, 10)),
            asst(ts(2026, 12, 1, 10, 12), "戻しました。"),
        ])
        got = self.turns()
        self.assertEqual(len(got), 2)
        first, last = got
        self.assertEqual(first["session"], "s1")
        self.assertEqual(first["date"], SINCE)
        self.assertTrue(first["corrected"])
        self.assertTrue(first["done_corrected"])
        self.assertFalse(first["asked_go"])
        self.assertFalse(first["long"])
        self.assertFalse(last["corrected"])
        self.assertFalse(last["done_corrected"])
        self.assertFalse(last["asked_go"])

    def test_last_turn_with_claim_and_question_text_gets_no_flags(self):
        self.write('s1', [
            user("直して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。このまま進めますか？"),
        ])
        (only,) = self.turns()
        self.assertFalse(only["corrected"])
        self.assertFalse(only["done_corrected"])
        self.assertFalse(only["asked_go"])

    def test_asked_go_needs_short_go_reply(self):
        self.write('go', [
            user("作業して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "このまま進めますか？"),
            user("  はい、進めて ", ts(2026, 12, 1, 10, 6)),
            asst(ts(2026, 12, 1, 10, 7), "進めました。"),
        ])
        self.write('long-reply', [
            user("作業して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "このまま進めますか？"),
            user("はい" + "あ" * 40, ts(2026, 12, 1, 10, 6)),
            asst(ts(2026, 12, 1, 10, 7), "進めました。"),
        ])
        first = {}
        for t in self.turns():
            first.setdefault(t["session"], t)
        self.assertTrue(first["go"]["asked_go"])
        self.assertFalse(first["long-reply"]["asked_go"])

    def test_wall_time_long_boundary(self):
        self.write('at-900', [
            user("調べて", ts(2026, 12, 1, 10, 0, 0)),
            asst(ts(2026, 12, 1, 10, 15, 0), "終わりました。"),
        ])
        self.write('at-901', [
            user("調べて", ts(2026, 12, 1, 10, 0, 0)),
            asst(ts(2026, 12, 1, 10, 15, 1), "終わりました。"),
        ])
        by_session = {t["session"]: t for t in self.turns()}
        self.assertFalse(by_session["at-900"]["long"])
        self.assertTrue(by_session["at-901"]["long"])

    def test_review_spawn_threshold(self):
        review = [("Agent", {"subagent_type": "general-purpose", "description": "code review"})]
        self.write('five', [user("見て", ts(2026, 12, 1, 9, 0))] + [asst(ts(2026, 12, 1, 9, 1), tools=review)] * 5)
        self.write('four', [user("見て", ts(2026, 12, 1, 9, 0))] + [asst(ts(2026, 12, 1, 9, 1), tools=review)] * 4)
        by_session = {t["session"]: t for t in self.turns()}
        self.assertTrue(by_session["five"]["review_heavy"])
        self.assertFalse(by_session["four"]["review_heavy"])

    def test_repl_spawns_and_waits(self):
        code = "agent({subagent_type: 'reviewer'}); agent({description: \"レビュー 2\"}); await sleep(5000)"
        repl = [("REPL", {"code": code})]
        self.write('six', [user("回して", ts(2026, 12, 1, 9, 0))] + [asst(ts(2026, 12, 1, 9, 1), tools=repl)] * 6)
        self.write('two', [user("回して", ts(2026, 12, 1, 9, 0))] + [asst(ts(2026, 12, 1, 9, 1), tools=repl)] * 2)
        by_session = {t["session"]: t for t in self.turns()}
        self.assertTrue(by_session["six"]["wait_heavy"])
        self.assertTrue(by_session["six"]["review_heavy"])
        self.assertFalse(by_session["two"]["review_heavy"])
        self.assertFalse(by_session["two"]["wait_heavy"])

    def test_repl_with_several_waits_counts_one_wait_each(self):
        code = "await sleep(1000); await sleep(2000); await sleep(3000)"
        repl = [("REPL", {"code": code})]
        self.write('five', [user("待って", ts(2026, 12, 1, 9, 0))] + [asst(ts(2026, 12, 1, 9, 1), tools=repl)] * 5)
        (only,) = self.turns()
        self.assertFalse(only["wait_heavy"])

    def test_bash_and_wait_tool_waits(self):
        waits = [("Bash", {"command": "gh run watch 123"})] * 3 + [("TaskOutput", {})] * 3
        self.write('six', [user("待って", ts(2026, 12, 1, 9, 0)), asst(ts(2026, 12, 1, 9, 1), tools=waits)])
        (only,) = self.turns()
        self.assertTrue(only["wait_heavy"])

    def test_until_is_inclusive_and_z_timestamps_use_local_date(self):
        # 2026-12-02 00:30 local, written as UTC
        local = datetime.datetime(2026, 12, 2, 0, 30).astimezone(datetime.timezone.utc)
        stamp = local.strftime('%Y-%m-%dT%H:%M:%S.000Z')
        self.write('late', [user("遅い", stamp), asst(stamp, "終わりました。")])
        self.assertEqual(self.turns(since=SINCE, until=SINCE), [])
        got = self.turns(since=SINCE, until=datetime.date(2026, 12, 2))
        self.assertEqual([t["date"] for t in got], [datetime.date(2026, 12, 2)])


class Files(Tree):
    def test_old_mtime_is_skipped_and_midnight_is_read(self):
        records = [user("直して", ts(2026, 12, 1, 10, 0)), asst(ts(2026, 12, 1, 10, 5), "修正しました。")]
        self.write('before', records, mtime=MIDNIGHT - 1)
        self.write('at', records, mtime=MIDNIGHT)
        got = self.turns()
        self.assertEqual([t["session"] for t in got], ['at'])

    def test_orchestra_cwd_on_one_record_skips_session(self):
        self.write('orch', [
            user("直して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。"),
            user("別件", ts(2026, 12, 1, 10, 6), cwd="/Users/x/claude-orchestra/state"),
        ])
        self.assertEqual(self.turns(), [])

    def test_sdk_cli_majority_skips_session(self):
        self.write('sdk', [
            user("直して", ts(2026, 12, 1, 10, 0), entrypoint="sdk-cli"),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。", ),
            user("次", ts(2026, 12, 1, 10, 6), entrypoint="sdk-cli"),
        ])
        self.assertEqual(self.turns(), [])

    def test_single_sdk_cli_among_cli_records_does_not_skip(self):
        self.write('mixed', [
            user("直して", ts(2026, 12, 1, 10, 0), entrypoint="sdk-cli"),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。"),
            user("次", ts(2026, 12, 1, 10, 6)),
        ])
        self.assertEqual(len(self.turns()), 2)

    def test_sidechain_user_does_not_open_and_sidechain_tools_do_not_count(self):
        review = [("Agent", {"subagent_type": "reviewer", "description": "review"})]
        sidechain = [{**asst(ts(2026, 12, 1, 10, 3), "枝の結果", tools=review), "isSidechain": True}] * 5
        self.write('side', [
            user("本題", ts(2026, 12, 1, 10, 0)),
            user("枝", ts(2026, 12, 1, 10, 1), isSidechain=True),
            asst(ts(2026, 12, 1, 10, 2), "本題の結果"),
        ] + sidechain)
        got = self.turns()
        self.assertEqual(len(got), 1)
        self.assertFalse(got[0]["review_heavy"])
        self.assertFalse(got[0]["long"])

    def test_malformed_lines_and_unreadable_file_are_skipped(self):
        self.write('good', [user("直して", ts(2026, 12, 1, 10, 0)), asst(ts(2026, 12, 1, 10, 5), "修正しました。")])
        self.write('junk', [
            "{not json",
            "[1, 2]",
            {"type": "user", "origin": {"kind": "human"}, "message": 5, "timestamp": ts(2026, 12, 1, 9, 0)},
            {"type": "assistant", "message": 5, "timestamp": ts(2026, 12, 1, 9, 1)},
            user("ok", ts(2026, 12, 1, 9, 2)),
        ])
        bad = self.write('bad', [user("直して", ts(2026, 12, 1, 10, 0))])
        os.chmod(bad, 0)
        try:
            if hasattr(os, 'geteuid') and os.geteuid() == 0:
                self.skipTest('root can read a chmod 000 file')
            got = self.turns()
        finally:
            os.chmod(bad, 0o644)
        sessions = [t["session"] for t in got]
        self.assertIn('good', sessions)
        self.assertIn('junk', sessions)
        self.assertNotIn('bad', sessions)

    def test_meta_non_human_and_angle_bracket_records_do_not_end_turn(self):
        review = [("Agent", {"subagent_type": "reviewer", "description": "code review"})]
        self.write('meta', [
            user("本題", ts(2026, 12, 1, 10, 0)),
            user("追加", ts(2026, 12, 1, 10, 1), isMeta=True),
            user("ツール結果", ts(2026, 12, 1, 10, 2), origin={"kind": "tool"}),
            user("  <command-name>/x</command-name>", ts(2026, 12, 1, 10, 3)),
            asst(ts(2026, 12, 1, 10, 4), tools=review),
            asst(ts(2026, 12, 1, 10, 5), tools=review),
            asst(ts(2026, 12, 1, 10, 6), tools=review),
            asst(ts(2026, 12, 1, 10, 7), tools=review),
            asst(ts(2026, 12, 1, 10, 8), tools=review),
        ])
        got = self.turns()
        self.assertEqual(len(got), 1)
        self.assertTrue(got[0]["review_heavy"])

    def test_next_prompt_comes_from_the_same_session_only(self):
        self.write('a', [user("直して", ts(2026, 12, 1, 10, 0)), asst(ts(2026, 12, 1, 10, 5), "修正しました。")])
        self.write('b', [user("違う", ts(2026, 12, 1, 11, 0))])
        by_session = {t["session"]: t for t in self.turns()}
        self.assertFalse(by_session["a"]["corrected"])
        self.assertFalse(by_session["a"]["done_corrected"])

    def test_next_turn_outside_window_still_gives_the_flag(self):
        self.write('s', [
            user("直して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。"),
            user("違う", ts(2026, 12, 2, 10, 0)),
        ])
        (only,) = self.turns()
        self.assertTrue(only["corrected"])
        self.assertTrue(only["done_corrected"])

    def test_turn_with_unparsable_opening_is_dropped_but_still_a_next_prompt(self):
        self.write('s', [
            user("直して", ts(2026, 12, 1, 10, 0)),
            asst(ts(2026, 12, 1, 10, 5), "修正しました。"),
            user("違う", "not-a-time"),
        ])
        got = self.turns()
        self.assertEqual(len(got), 1)
        self.assertTrue(got[0]["corrected"])

    def test_missing_projects_dir_gives_empty_list(self):
        self.assertEqual(transcripts.human_turns(os.path.join(self.root, 'nope'), SINCE, UNTIL), [])


if __name__ == '__main__':
    unittest.main()
