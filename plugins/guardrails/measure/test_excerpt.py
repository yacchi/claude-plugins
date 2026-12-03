import datetime
import json
import os
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import excerpt  # noqa: E402


def stamp(h, m, s=0):
    return '2026-12-01T%02d:%02d:%02d.000Z' % (h, m, s)


def t(h, m, s=0):
    return datetime.datetime(2026, 12, 1, h, m, s, tzinfo=datetime.timezone.utc)


def user(text, when, **extra):
    return {'type': 'user', 'timestamp': when, 'origin': {'kind': 'human'}, 'message': {'role': 'user', 'content': text}, **extra}


def asst(when, text=None, tools=(), **extra):
    content = []
    if text is not None:
        content.append({'type': 'text', 'text': text})
    for name, inp in tools:
        content.append({'type': 'tool_use', 'name': name, 'input': inp})
    return {'type': 'assistant', 'timestamp': when, 'message': {'role': 'assistant', 'content': content}, **extra}


def reprompt(text, when):
    return {'type': 'user', 'timestamp': when, 'origin': {'kind': 'plugin', 'name': 'guardrails'}, 'message': {'role': 'user', 'content': text}}


FIXTURE = [
    user('最初の依頼', stamp(10, 0)),
    asst(stamp(10, 1), text='調べます', tools=[('Read', {'file_path': 'src/app.ts'})]),
    asst(stamp(10, 2), text='   ', tools=[('Bash', {'description': 'run tests', 'command': 'npm test'})]),
    asst(stamp(10, 3), text='完了しました'),
    reprompt('[guardrails] check', stamp(10, 4)),
    asst(stamp(10, 4, 30), text='side reply', isSidechain=True),
    asst(None, text='untimed', tools=[('Grep', {'pattern': 'x'})]),
    user('次の依頼', stamp(10, 5)),
]


class ExcerptTest(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.tmp = self._tmp.name
        os.makedirs(os.path.join(self.tmp, 'p'))
        with open(os.path.join(self.tmp, 'p', 'session-1.jsonl'), 'w', encoding='utf-8') as f:
            for rec in FIXTURE:
                f.write(json.dumps(rec, ensure_ascii=False) + '\n')
        self.records = excerpt.load_transcript(self.tmp, 'session-1')

    def tearDown(self):
        self._tmp.cleanup()

    def test_load_drops_sidechain_records(self):
        self.assertEqual(len(self.records), 7)
        self.assertFalse(any(rec.get('isSidechain') is True for rec in self.records))

    def test_load_reads_only_the_first_sorted_match(self):
        for project, text in (('a', 'from a'), ('b', 'from b')):
            os.makedirs(os.path.join(self.tmp, 'q', project))
            with open(os.path.join(self.tmp, 'q', project, 'session-9.jsonl'), 'w', encoding='utf-8') as f:
                f.write(json.dumps(user(text, stamp(9, 0)), ensure_ascii=False) + '\n')
        records = excerpt.load_transcript(os.path.join(self.tmp, 'q'), 'session-9')
        self.assertEqual(records[0]['message']['content'], 'from a')
        self.assertEqual(len(records), 1)

    def test_load_returns_empty_for_missing_or_unreadable(self):
        self.assertEqual(excerpt.load_transcript(self.tmp, 'session-404'), [])
        self.assertEqual(excerpt.load_transcript(os.path.join(self.tmp, 'nope'), 'session-1'), [])
        os.makedirs(os.path.join(self.tmp, 'a', 'session-2.jsonl'))
        self.assertEqual(excerpt.load_transcript(self.tmp, 'session-2'), [])

    def test_human_prompts_skip_reprompts(self):
        self.assertEqual(excerpt.human_prompts(self.records), [(t(10, 0), '最初の依頼'), (t(10, 5), '次の依頼')])

    def test_prompt_at(self):
        self.assertEqual(excerpt.prompt_at(self.records, t(9, 59)), '')
        self.assertEqual(excerpt.prompt_at(self.records, t(10, 0)), '最初の依頼')
        self.assertEqual(excerpt.prompt_at(self.records, t(10, 4, 59)), '最初の依頼')
        self.assertEqual(excerpt.prompt_at(self.records, t(10, 5)), '次の依頼')

    def test_next_human(self):
        self.assertEqual(excerpt.next_human(self.records, t(9, 59)), '最初の依頼')
        self.assertEqual(excerpt.next_human(self.records, t(10, 0)), '次の依頼')
        self.assertEqual(excerpt.next_human(self.records, t(10, 5)), '')

    def test_reply_at_default_includes_equal_time(self):
        self.assertEqual(excerpt.reply_at(self.records, t(10, 3)), '完了しました')
        self.assertEqual(excerpt.reply_at(self.records, t(10, 0)), '')

    def test_reply_at_strict_excludes_equal_time_and_skips_whitespace(self):
        self.assertEqual(excerpt.reply_at(self.records, t(10, 3), strict=True), '調べます')

    def test_reply_at_ignores_sidechain_and_untimed(self):
        self.assertEqual(excerpt.reply_at(self.records, t(10, 10)), '完了しました')

    def test_reprompt_between_bounds(self):
        self.assertEqual(excerpt.reprompt_between(self.records, t(10, 3), t(10, 4)), t(10, 4))
        self.assertIsNone(excerpt.reprompt_between(self.records, t(10, 4), t(10, 10)))
        self.assertEqual(excerpt.reprompt_between(self.records, None, t(10, 4)), t(10, 4))
        self.assertIsNone(excerpt.reprompt_between(self.records, None, t(10, 3, 59)))

    def test_calls_between_bounds_and_detail_choice(self):
        self.assertEqual(excerpt.calls_between(self.records, t(10, 1), t(10, 2)), 'Read src/app.ts\nBash npm test')
        self.assertEqual(excerpt.calls_between(self.records, None, t(10, 1)), 'Read src/app.ts')
        self.assertEqual(excerpt.calls_between(self.records, t(10, 1, 1), t(10, 2)), 'Bash npm test')
        self.assertEqual(excerpt.calls_between(self.records, t(10, 3), t(10, 10)), '')

    def test_calls_between_detail_edge_cases(self):
        records = [
            asst(stamp(11, 0), tools=[('Agent', {})]),
            asst(stamp(11, 0), tools=[('Grep', {'file_path': 3, 'pattern': 'foo'})]),
            asst(stamp(11, 0), tools=[('X', 'not a dict')]),
            asst(stamp(11, 0), tools=[('Bash', {'command': 'y' * 300})]),
        ]
        lines = excerpt.calls_between(records, None, t(11, 0)).split('\n')
        self.assertEqual(lines[0], 'Agent ')
        self.assertEqual(lines[1], 'Grep foo')
        self.assertEqual(lines[2], 'X ')
        self.assertEqual(len(lines[3]), 100)
        self.assertEqual(lines[3], ('Bash ' + 'y' * 300)[:100])

    def test_calls_between_keeps_last_twelve_lines(self):
        tools = [('Grep', {'pattern': 'p%d' % i}) for i in range(14)]
        records = [asst(stamp(12, 0), tools=tools)]
        lines = excerpt.calls_between(records, None, t(12, 0)).split('\n')
        self.assertEqual(len(lines), 12)
        self.assertEqual(lines[0], 'Grep p2')
        self.assertEqual(lines[-1], 'Grep p13')

    def test_garbage_input_never_raises(self):
        garbage = [None, 'x', {'timestamp': 5}]
        self.assertEqual(excerpt.prompt_at(garbage, t(10, 0)), '')
        self.assertEqual(excerpt.next_human(garbage, t(10, 0)), '')
        self.assertEqual(excerpt.reply_at(garbage, t(10, 0)), '')
        self.assertIsNone(excerpt.reprompt_between(garbage, None, t(10, 0)))
        self.assertEqual(excerpt.calls_between(garbage, None, t(10, 0)), '')
        self.assertEqual(excerpt.human_prompts(garbage), [])

    def test_meta_and_angle_bracket_prompts_are_not_human_prompts(self):
        records = [
            user('メタ', stamp(13, 0), isMeta=True),
            user('<command-name>x</command-name>', stamp(13, 1)),
            reprompt('[guardrails] again', stamp(13, 2)),
        ]
        self.assertEqual(excerpt.human_prompts(records), [])

    def test_pushback_words(self):
        for word in ('見当違い', '的外れ', '関係ない', '関係なし', '無関係', '誤検知', '余計な', '不要な確認',
                     'そうじゃな', 'そうではな', '違う', '違います', 'irrelevant', 'False Positive',
                     'not applicable', 'unnecessary', "that's wrong"):
            self.assertIsNotNone(excerpt.PUSHBACK.search(word), word)
        self.assertIsNone(excerpt.PUSHBACK.search('完了しました'))


if __name__ == '__main__':
    unittest.main()
