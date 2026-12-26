# orchestra

[English](README.md) | 日本語

**コスト階層型のマルチエージェント実行**のための Claude Code プラグインです。高価な指示役モデル(Fable/Opus など)が作業を分解してオーケストレーション用のスクリプトを書き、`agent-exec route` がタスクごとに使える最も安い実装役を選び(light と standard は Claude Haiku、予備と独立レビューは pi などの外部実行系)、機械のゲートが結果を検査し、機械で判定できない点を Sonnet のレビュー役が 1 回みて、指示役には構造化された合否の判定だけが返ります。

## なぜ必要か

すべての手順を最も高価なモデルで実行すると、そこまでの能力が要らない作業にも費用がかかります。`orchestra` は PoC で確かめた進め方を形にしたものです。実装は安いモデルに、正しさは機械に判定させ(テストと静的検査、それで足りなければモデルと証明)、機械では判定できない判断だけを中位モデルに任せ、高価な指示役は計画と例外対応以外では作業に関わりません。

## 仕組み

```mermaid
flowchart TD
    U["利用者の依頼"] --> I["指示役 (Fable / Opus)<br/>依頼ごとにレーンを判定<br/>(SessionStart で注入されたルーター)"]
    I -->|"EXPRESS: 自己完結した 1 つの変更、<br/>または会話・読み取りのみ"| E["直接処理するか、安いワーカー 1 つに任せ<br/>指示役自身が確認する"]
    E -.->|"途中で範囲が広がった"| O
    I -->|"ORCHESTRATED: それ以外すべて、<br/>判断に迷うとき"| O["orchestra:run スキル<br/>作業を分解し、契約とスクリプトを書く<br/>実装ファイル・ログ・差分は読まない"]
    O --> W["Workflow パイプライン<br/>(使えなければ orchestra-delegate)"]
    W --> L["light クラスの実装役<br/>agent-exec route: 既定は Claude Haiku、<br/>予備は pi"]
    L --> G["agent-exec gate<br/>所有範囲、凍結ファイル、<br/>検証、検査"]
    G -->|"赤: 指摘を実装役へ戻す<br/>(レビューなし、赤は最大 3 回)"| L
    G -->|"緑"| R["orchestra-review<br/>(Sonnet: 意図、セキュリティ、<br/>コスト、方針)"]
    R -->|"FAIL: 新しいワーカーで<br/>修正 1 回 (レビューは最大 2 回)"| L
    R -->|"PASS、または needsInstructor"| V["構造化された判定だけを返す<br/>pass, summary, feedback,<br/>optional_hardening, needsInstructor"]
    V --> I
```

- **2 つのレーン。** `SessionStart` コマンドフックがルーターを注入し(Team/Enterprise のログインで組み込みの `cc-plugin-sec-default` が載っている環境でも動きます)、指示役は依頼ごとにレーンを判定します。EXPRESS(自己完結した 1 つの変更、または会話・読み取りのみ)は直接処理し、それ以外と判断に迷うものはすべて `orchestra:run` の手順に従います。判定は依頼をまたいで持ち越しません。
- **2 つの実行経路。** Dynamic Workflows(推奨。指示役が同梱の `orchestra:pipeline` をタスク一覧つきで実行する。`skills/run/SKILL.md` §5 を参照)と、Workflows が使えない環境での `orchestra-delegate` によるサブエージェントの入れ子です。
- **機械のゲートを通してからレビュー。** 作業のたびに `agent-exec gate` が、タスクの作業ツリーについて、ファイルの所有範囲、凍結ファイル、タスクの検証コマンド、設定された検査を確かめます。赤のゲートは、レビューせずに実装役へ戻します(赤は最大 3 回)。緑のゲートは 1 回レビューを受け、そのあと修正は最大 1 回で、差分だけを見る再ゲートが続きます。差し戻しには、何を壊しているかの引用が必須です。契約が求めていない改善は `optional_hardening` に回し、合否には影響させません。
- **ワーカーの隔離。** 作業ツリーに未コミットの変更があると、`agent-exec dispatch` はワーカーごとに専用の git worktree を用意します。さらにフックが、サブエージェントによる破壊的な VCS コマンドや、利用者のメインの作業ツリーへの書き込みを止めます。
- **サンドボックスと学習済み許可。** CLI ワーカーには既定で OS サンドボックスを適用します。キャッシュへの拒否は学習でき、それ以外は `needsPermission` として指示役に返り、`agent-exec sandbox allow` で許可します。
- **ウォッチドッグ。** 壁時計時間、アイドル時間、同一ツール呼び出しの反復を制限し、暴走したワーカーを止めて構造化された修正・エスカレーション信号を返します。

**どちらの経路でも守るべきルールが 1 つあります**: エージェントを呼び出すときは必ず `model` か `agentType` を明示してください。どちらも省くと、起動されたエージェントはセッションの(高価な)モデルを黙って引き継ぎ、コスト階層化が成り立たなくなります。

## インストール

このプラグインは `yacchi-plugins` マーケットプレイスで配布しています:

```text
/plugin marketplace add yacchi/claude-plugins
/plugin install orchestra@yacchi-plugins
```

`agent-exec` CLI(pi への振り分け、ワークツリー隔離、`wave run`、フックが使います)は Go で書かれており、初回の実行時にソースからビルドします。[mise](https://mise.jdx.dev/)(`tools/agentexec/.go-version` で固定した Go の版を使います)か、`PATH` 上の Go が必要です。初回の呼び出しで数秒かけてビルドし、バイナリを `~/.cache/claude-orchestra/agent-exec/` に保存します(ソースのハッシュ、OS、CPU アーキテクチャごとに分けます)。`agent-exec doctor`(`/orchestra:setup` が実行します)で事前にビルドできます。

**Windows** では WSL なしでそのまま動きます。[Git for Windows](https://gitforwindows.org/) が必要です。Claude Code の Bash・フック・agent-exec のシェルコマンドはその `sh.exe` で動き、フックは `PATH` 上の `git` からその場所を見つけます。PowerShell でだけ有効にしている mise でも、固定した版の Go(mise のインストール先)か winget で入れた `mise.exe` を見つけて使います。開発者モードは不要です(無効のときはシンボリックリンクを作らず、コピー・ハードリンク・ジャンクションで代わりにします)。Windows で使えないもの: サンドボックス(Seatbelt・Landlock・bwrap・srt)は無いため、ワーカーはサンドボックスなしで動きます。herdr ホストも使えません(herdr に Windows 版が無いため)。Orca ホストは使え、端末を Git Bash で開きます。

Claude Code の中では shim は不要です。プラグインの `bin/` ディレクトリが Bash ツールの `PATH` に `agent-exec` を載せます。`agent-exec install` が引き続き必要なのは、Claude Code の外で `agent-exec` を名前で呼ぶシェル、つまり pi ワーカーのシェル(pi は子プロセスとして動き、プラグインの `bin/` を受け取るとは限りません)とご自身のターミナルです。ランナーは実行中のバイナリを絶対パスで起動し、herdr のペインは Claude Code のセッションを動かすため `bin/` を受け取るので、どちらも shim を必要としません。

ローカルで開発する場合は、マーケットプレイスのリポジトリのルートをローカルのマーケットプレイスとして追加します:

```text
/plugin marketplace add ./
/plugin install orchestra@yacchi-plugins
```

配布前にマーケットプレイスのリポジトリのルートで検証します:

```bash
claude plugin validate .
```

## 使い方

インストールすると、Opus/Fable のセッションではルーターが自動で有効になります(Sonnet/Haiku のセッションには何も注入しません)。手順を明示的に呼び出す場合:

```text
/run
```

コスト階層型の委譲が向いている作業を説明するだけでも、Claude がスキルを自動で呼び出します。手順の中で指示役は次のことを行います:

1. 作業を分解し、タスクごとの契約(文字どおりの仕様、検証コマンド、レビューの依頼文)を定める。
2. 同梱の Workflow パイプライン(`orchestra:pipeline`)にタスク一覧を渡して実行する。各タスクを light クラスの実装役 → ゲート → `orchestra-review` → 最大 1 回の修正と再ゲート、と流す。設計の裁量があるタスクは `orchestra-deep`(Opus)に回す。
3. 生のログや差分、途中の成果物は受け取らず、構造化された判定だけを受け取る。

実行の作業は、作業中のチェックアウトの外にあるリクエストワークスペースに集まり、各機能の統合ツリーはそのリクエストのアセンブリに merge されます。実行が green で終わると、orchestra はそのアセンブリを作業中のブランチに、利用者の identity で 1 つのコミットとして取り込みます(`isolation.land: auto`、既定)。`wave run` は最後の merge のあとにプランの `commit_message` で、`agent-exec isolate merge` は merge の直後にそのメッセージで取り込みます。チェックアウトがリポジトリの既定ブランチ(`main`、`master`、`origin/HEAD`)のときは、先に `feature/<slug>` を作って切り替え、そこに取り込みます。既定ブランチに勝手に取り込むことも、push することもありません。取り込めないとき(未コミットの変更が重なる、競合するなど)は何も変えずに報告します。依頼したときだけ取り込みたい場合は `isolation.land: ask` にし、チェックアウトから `agent-exec isolate land -m "<message>"` を実行します。Claude Code の Agent が作った worktree の結果も `agent-exec isolate land --path <worktree> -m "<message>"` で同じように取り込みます。orchestra や Agent の worktree のブランチを手で merge するとフックが拒否します。orchestra が作るツリーはすべて `~/.local/state/claude-orchestra` の下に置かれます。リクエストに属するものはそのリクエストワークスペースに、それ以外の作業ツリーは `worktrees/<repo>-<hash8>/` に置き、チェックアウトの隣には作りません。Orca でまとめて隠すには、Orca の全体設定の `customWorktreeVisibilitySources` に、このディレクトリを `rootPath`(絶対パス)として 1 つ追加します(`skills/run/references/isolation.md` を参照)。

付属のスキル:

| スキル | 用途 |
|---|---|
| `/setup` (`orchestra:setup`) | pi の有無を調べ、対話形式で `orchestra.yaml` を書く |
| `/cleanup` (`orchestra:cleanup`) | リポジトリに残った orchestra の worktree とブランチを片付ける |
| `/line` (`orchestra:line`) | 長時間の自律処理を Stacked PR の 1 本のラインで進める (仕分け、リポジトリごとに 1 担当、引き継ぎ、担当へのプロンプトに必ず入れる文、停滞の知らせへの対処) |

## 検証つきの仕様

計画は、実装を始める前に仕様を検査できます。

- **要件は性質になります。** 各性質には、それを確かめられる最も軽い手段を割り当てます: `types`(型)、`static`(静的検査)、`tests`(テスト)、`pbt`(性質に基づくテスト)、`stateful-pbt`(状態を持つ PBT)、`judge`(判定器)、`replay`(モデルの実行の再現)、`model-check`(モデル検査)、`solver`(ソルバー)、`proof`(証明)。多くの計画は型、静的検査、テストのような軽い手段だけで足ります。
- **実装の前に凍結します。** 形式的な記述、モデル、判定器、性質に基づくテストは、実装より前に書いて検査し、凍結します。凍結したファイルを変えたワーカーは差し戻され、誤りがあれば編集ではなくエスカレーションとして返ります。
- **正しさは機械が判定します。** 証明の検査、モデル検査、ソルバー、PBT、再現、テスト、静的検査がコードの正しさを判定します。`orchestra-review` が判定するのは、意図、セキュリティ、コスト、開発方針だけです。
- **形式ツールは任意です。** 検査が形式ツールを指定した計画だけが、そのツールを必要とします。何も指定しない計画では、何も入れる必要はありません。

| ツール | 用途 | インストール | ダウンロード (macOS arm64) |
|---|---|---|---|
| Lean | 判定器、証明 | `agent-exec tools install lean` | 974 MB(展開後 3.5 GB) |
| Quint と TLC | モデル検査、再現に使う実行 | `agent-exec tools install quint` | 270 MB。`node` が `PATH` に必要 |
| Z3 | ソルバー | `agent-exec tools install z3` | 47 MB |

ツールがない場合、計画の早い段階で、インストールのコマンドとサイズを示して確認し、検証段階の前で待ちます。利用者の同意なしに何もダウンロードせず、代わりに弱い手段を使うこともありません。`agent-exec doctor` で各ツールの状態を確認できます。詳しくは [`skills/run/references/verification.md`](skills/run/references/verification.md) を参照してください。

## 設定

設定は 4 つの層を後勝ちで深くマージします: 組み込みの既定値 ← `~/.claude/orchestra.yaml` ← `.claude/orchestra.yaml` ← `.claude/orchestra.local.yaml`。プロジェクトの設定ファイルには変えたいキーだけを書けば足ります。マージ結果は `agent-exec config` で確認できます。

- **`tiers`** — クラス/役割(`light`、`standard`、`deep`、`review`)ごとの Claude のモデル。振り分け先が `claude` になったときに使われます。加えて `planner`(既定は opus/xhigh。骨格を書く段)は、`agent-exec plan next` の応答に従って起動され、振り分けは通しません。
- **`planning`** — planner が書いた骨格の Codex による外部レビュー(`review`、`agent-exec plan review` で実行)、骨格を 1 度だけ書き直させる判定(`redo_when`)とその役(`redo`、初期値は opus/max)、仕様書き役(`writer`、初期値は sonnet/high)と同時に動かす数(`writers_concurrent`、既定 8)です。計画が少数のタスクを超える場合は 5 段で進みます。指示役は `agent-exec plan next` の応答に従って起動するだけです。まず planner が骨格を書き、次に Codex がそれをレビューし、続いて `orchestra-spec-writer` が最大 4 パッケージずつ並列に仕様書を書き、次に `orchestra-spec-integrator`(Opus)が全仕様書を読んで仕様書どうしの矛盾を直します。`agent-exec plan lint` が骨格と各仕様書を検査します。最後の段で仕様を検証して凍結します。`orchestra-verifier` が各仕様チェックの凍結ファイルを書いて `agent-exec plan verify` を実行し、続いて `orchestra-review` が凍結後の仕様をレビューします(どちらも Opus、effort は high で固定)。仕様チェックにファイルがなければこの段は飛ばします。
- **`external_executors`** — pi などを実装役やレビュー役として使います。既定で有効ですが、実際に使えるかどうかで選別されるため、CLI が入っていなければすべて `claude` に振り分けられます。Claude Code の中では同梱の `agent-exec` ラッパーが既に `PATH` に載っており、`agent-exec install` は Claude Code の外のシェル向けです。推奨は `Bash(agent-exec:*)` の許可ルール 1 つを加えることです。
- **`tools`** — 実行役のバイナリ(pi、herdr)を決まった版で orchestra 専用の状態ディレクトリに入れます(`agent-exec tools install`)。pi は既定で専用のエージェントディレクトリを使うため、個人の pi の設定はワーカーに届きません。
- **`sandbox.network`** — herdr ホストの外向き通信を sandbox-runtime(srt)でドメイン許可リストに絞ります。遮断した接続は記録してパッケージごとに表示し、`agent-exec sandbox allow-domain` で動いたまま許可できます(既定は `api.anthropic.com` のみ)。
- **`interactive_host`** — `wave run` で Claude 系のパッケージを動かすホストを選びます: `herdr`、`orca`、`none`(既定は `auto`)。
- **`isolation.exclude_paths`** — 依存関係やキャッシュのディレクトリを追跡しているコミットを開始点にすると、`wave run` と `dispatch` は拒否します。追跡させたままにする必要があるものは `isolation.keep_paths` で例外にします。
- **`isolation.land`** — `auto`(既定)は green で終わった実行を作業中のブランチに取り込みます(既定ブランチにいるときは新しい `feature/<slug>`)。`ask` は依頼したときだけ取り込みます。
- **`wave.verify_mode`** — `final`(既定): 途中のテストでパッケージを止めません。パッケージごとには `fast` 指定の検査だけを記録として流し、テスト一式は最後に一度回して、失敗は緑になるまで修正パッケージとして並列に投入します。`gated` は従来どおり赤で止めます。`wave.max_in_flight: auto` では、始められるパッケージ(依存先が統合済みで、`files_owned` が動いている作業と重ならないもの)をすべて始め、依存の連鎖が長いものを優先します。機械は、重いコマンドを機械全体で数本ずつしか走らせないこと(install とビルドは `throttle.heavy_slots`、テスト・lint・型チェックは専用の `throttle.test_slots`)と、OS がメモリ不足を示している間は新しい起動を待つことで守ります。実行は `wave stop` か、指定した場合は `--budget-usd` に届くまで続き、使用量は定期的に通知します。
- **`priority`** — クラス/役割ごとの実行系の優先順。順に候補をたどる処理は `agent-exec route` / `agent-exec dispatch` が行い、指示役が手作業でたどることはありません。
- **`usage_routing`** — サブスクリプションの残量を見たルーティング。候補の背後にあるプラン(`claude` は Claude、`openai-codex/...` のモデルで動く `pi` は ChatGPT)が 5 時間枠の 80% 以上か 7 日枠の 90% 以上を使っていれば、余裕のある次の候補に回します。降格はソフト(全候補が上限近くなら無視)で、照会はキャッシュされ、失敗しても通常どおりルーティングします。`--no-usage` か `ORCHESTRA_USAGE_ROUTING=0` で無効にでき、現在値は `agent-exec doctor` の `usage_limits` で確認できます。
- **`enforcement.*`** — フックによる防護(`worker_vcs`、`worker_tree`、`worktree_lease`、`session_cleanup`、`turn_edits`、`opus_generalist`、オプトインの `light_class`、`opt_in`、`orchestra_merge`、`stall`)。`stall` は停滞の見張りで、main loop が起こしたエージェントを起動の時点から見張り、子孫を含めた transcript が 20 分 (自分の裏の作業を待っているときは 10 分) 動かなければ handoff ファイルを書いて指揮者に知らせ、誰も動かなければ利用者に通知します。`opt_in` は、オプトインが無くても依頼 1 件につき `orchestra-delegate` を 1 体だけ自動で動かし(1 タスクで済む作業)、それ以外のオーケストレーション用エージェントは `/orchestra:run` で利用を開始するか確認に一度答えるまで起動を拒否します(引数は不要で、会話にある依頼をそのまま実行します。確認のときは `/orchestra:run` が入力欄の候補として出ます。Tab で受け取り、送信は利用者が行います)。`orchestra_merge` は `orchestra/*` ブランチを利用者のブランチへマージすることを拒否するため、`agent-exec isolate land` を使ってください。新しい 2 つの防護は既定で有効です。元からある防護には回避用のマーカーと環境変数による無効化スイッチがあり、`"off"` で個別に、`ORCHESTRA_ENFORCEMENT=off` で新しい 2 つと停滞の見張りを無効化できます (停滞の見張りは `ORCHESTRA_STALL_GUARD=off` でも止まります)。
  - `usage_guard`: 5 時間枠が 95% 以上のとき、新しい `Agent`/`Task`/`Workflow` の呼び出しを拒否します（`"off"` または `ORCHESTRA_USAGE_GUARD=off` で無効）。
  - `fanout`: planner の子エージェントを合計 6、同時稼働 2 までに制限し、scout と checker のツール呼び出しはそれぞれ 15 回と 8 回まで、spec writer は 80 回までです（担当するパッケージ全体で、Write と Edit は数えません）（`"off"` または `ORCHESTRA_FANOUT_GUARD=off` で無効）。
  - `resume_max_tokens`（既定 200000、`resume_max_tokens_by_model` で Haiku は 100000）: コンテキストが floor(0.9 × 上限) 以上のエージェントへの `SendMessage` による再開を拒否します（Haiku は 90k、他のモデルは 180k）。代わりに、要点をまとめた引き継ぎを渡して新しいエージェントを起動してください（`"off"`、`0`、または `ORCHESTRA_RESUME_GUARD=off` で無効）。

コメント付きの全項目は [`examples/orchestra.yaml`](examples/orchestra.yaml) を、マージの手順と各オプションは [`skills/run/references/config.md`](skills/run/references/config.md) を参照してください。`/setup` を使えばファイルを代わりに編集してくれます。

### HUD

orchestra のエージェント（`orchestra:*` サブエージェントと Workflow のエージェント）が動いている間、プロンプトの上に帯（band）を表示します。ターミナルとデスクトップで表示され、モバイルと VS Code の画面には帯は描きません。完了すると自動で消えます。

帯の 1 行目は要約です: `orch ▸ 3 running · haiku 2 · sonnet 1 · ext 1 │ r1 (Acme) · wave 12/40 · 5 running · 2 needs · ~35m`。`ext` は外部の pi 実行、`✗N` はレビュー失敗数です。ウェーブの部分は、run id、その run のアカウント（括弧内）、統合済み/全パッケージ数、実行中のパッケージ数、未解決の needs 数、残り時間の見込みの順に並びます。複数のウェーブは並べて表示します。ウェーブを追跡しているとき、この行には「詳細」ボタンが付きます。押すと実行中のパッケージ、needs、次に始まるものが展開され、「畳む」で元に戻ります。帯は既定で畳まれています。帯にフォーカスがあるときはホットキー `o`、ctrl+x tab でも操作できます。Claude Code のエンジン自身の `[-]`（ctrl+x ctrl+a）は、要約を含む帯全体を隠します。帯は survey と `orchestra` ペインに場所を譲ります。

ウェーブは、それを起動する `agent-exec wave run --state <path>` から追跡します。起動するのはメインスレッド（通常は `run_in_background`）か、監視役のサブエージェント `orchestra:orchestra-wave`（`wave run --detach` のあと `wave wait --state <path>`）で、それ以外のサブエージェントの呼び出しは無視します。各 run は、起動したときのプロファイルの claude.ai アカウントを記録します。アカウント名は組織名（なければメールアドレス）で、uuid は使いません。`agent-exec status whoami` で現在のプロファイルのアカウントを確認できます。

`orchestra` ペインには追跡中の各ウェーブの詳細を表示します。run id、統合済み/全数、経過時間、残り時間、コストに続けて、実行中のパッケージ（`id  cls→model  phase  経過/見積もり`、フェーズは 実装/検証/修正/統合/待機）、needs、次に始まるもの、直近に統合したものです。ペインは頼んだときだけ開きます。`/orchestra:progress` で開閉でき、ペイン内の「閉じる」ボタン（ホットキー `x`）でどの画面からでも閉じられます。

`agent-exec` 自身（モデルも claude.ai へのログインも使いません）が 1 つのファイル `~/.local/state/claude-orchestra/status.json`（[`docs/status-file.md`](docs/status-file.md)）を最新に保ちます。どのプロファイルから動かしたものも含め、このマシンのすべてのウェーブのランナーと planner が載ります。`summary` にはリポジトリ名、パス、パッケージ名を含めないので（動いているものがあるか、run と計画の数、対応が必要な数だけです）、これだけを公開できます。表示は読み取り専用で、承認は自分のセッションで行います。ランナーが終了したときに途中だったパッケージは「中断」として出ます（`progress.interrupted`、行には `· N interrupted`）。監視役の進捗の行とプッシュ通知が、ホップごと、need ごとに状況を伝えます。ワーカーは終える前に、いま触ったコードを一度見直します。そこで見つけた疑いや、担当外のファイルに必要な変更は、run が終わるか対応を求めるたびに、Claude が処理し終えるまで名前を挙げて知らせます。

トースト表示は注目すべき失敗（レビュー FAIL、`needs-permission`、`runaway`、`unavailable`、`ESCALATE`、エージェントエラー）のときと、ウェーブの新しい need ごとに 1 回だけです。このマシンのすべてのウェーブと、その前の planner の計画（いまの段、未解決の質問の数）は、上記の状態ファイルに載ります。`hud` プラグインオプション（既定はオン）で帯、ペイン、トーストを無効にできます。

### ボード (claude.ai のダッシュボード)

`/orchestra:board` は、アカウントごとに 1 つの claude.ai のページ（orchestra のダッシュボード）を扱います。Claude Code には組み込みの `/dashboard` があるため、名前を分けています。

- **初回:** プロファイルで最初に `/orchestra:board` を実行すると、Claude にプラグインのページ `dashboard/dashboard.html` を claude.ai の Artifact として公開させ、サイドバーにピン留めさせます。これで、どのセッションからでも claude.ai のアプリ（スマートフォンを含む）からページを開けます。フックモジュールは、その公開で得た URL を自分のストアに記録します。ストアは Claude の設定ディレクトリにあり、ccprofile のプロファイルごと（ほぼアカウントごと）に 1 ページです。
- **それ以降:** ページへの反映はモデルではなく、フックモジュールが行います。`~/.local/state/claude-orchestra/status.json` の内容を、そのセッションのサインインを使って ArtifactData でページに写します。各アカウントは自分のページだけを書き、ほかの組織のページには書きません。書き込みはマシンごとに 1 つのドキュメントに対して行い、要約が変わったときを除いて最短 `heartbeat_s`（既定 60 秒）に 1 回です。このマシンで変化を最初に見つけたセッションだけが書きます（`~/.local/state/claude-orchestra/dashboard/` の claim ファイルで調停します）。各 run の `pid` と `state` のパスは載せません。
- **書くときの条件:** ArtifactData は `permissions.allow` に関係なく書き込みのたびに確認を求めます。この確認はほかの呼び出しと同じく決着します。auto mode では分類器が判断し、それ以外のモードではセッションで最初の 1 回だけダイアログが出ます。権限設定で拒否されているときや、その確認で断ったときは、そのセッションではボードを書きません。理由はセッションごとに 1 回 toast で知らせ、`agent-exec doctor` の hooks の警告にも出します。`/orchestra:board` で改めて確認します。ホストされたワーカーのセッションと `-p` の実行では書きません。別のアカウントが公開したページには書きません。
- **ページの内容:** どのアカウントのページにも、マシンのすべての run と計画、各 run のアカウント、最後に書いたアカウントが表示されます。古いときは警告が出ます。表示のみで、承認は指示役のセッションで行います。
- **操作:** `/orchestra:board` はページの URL を表示します（書けていない場合はその理由）。`/orchestra:board publish` はページを公開し直します（プラグインを更新した後など）。`/orchestra:board forget` は URL を忘れます（ページは claude.ai に残ります）。
- ボードは `hud` オプションに従いません。止めるには `/orchestra:board forget` を使います。
- 設定キー `dashboard` は 0.73.0 で廃止されました。指定すると設定エラーになり、`/orchestra:board` を案内します。何も設定されません。

### Copilot CLI / opencode からの移行

v0.43.0で、同じモデルへより速く軽く到達できるpiを採用し、Copilot CLIとopencodeの実行役を削除しました。
Copilotのモデルはpiの`github-copilot/*`、ChatGPTサブスクリプションのモデルは`openai-codex/*`を使います。単体の Codex CLI エグゼキュータは 0.52.0 で削除され、同じモデルは pi で動かします。
どちらのプロバイダも`agent-exec pi login --provider <id>`でログインし(Claudeが実行してURLとコードを表示するので、ユーザーはそれを開くだけ)、古いキーを削除するため`orchestra:setup`を再実行してください。

## 構成

| パス | 役割 |
|---|---|
| `agents/orchestra-light.md` | 機械的な実装を担うワーカー(Haiku) |
| `agents/orchestra-deep.md` | 設計判断を伴う実装を担うワーカー(Opus) |
| `agents/orchestra-review.md` | 機械で判定できないこと(意図、セキュリティ、コスト、開発方針)を判定します。作業のあと、また計画の凍結済み仕様に対して使います(Sonnet。凍結後の仕様のレビューは Opus) |
| `agents/orchestra-delegate.md` | Workflows が使えない環境での中間管理役(Sonnet) |
| `agents/orchestra-planner.md` | 骨格を書く planner: パッケージ、固定するインターフェース、見積もり。自分の骨格を Codex にレビューさせます(Opus/xhigh) |
| `agents/orchestra-spec-writer.md` | 骨格から最大 4 パッケージ分の仕様書を順に書きます(モデルと effort は `planning.writer`) |
| `agents/orchestra-spec-integrator.md` | 全仕様書を読み、仕様書どうしの矛盾を直します(Opus、effort は計画の難しさから決まります) |
| `agents/orchestra-verifier.md` | 各仕様チェックの凍結ファイルを書き、`plan verify` が通るまで実行します(Opus/high) |
| `agents/orchestra-scout.md` | planner の予算管理された子エージェント。範囲を絞った読解の問い 1 件に答える |
| `agents/orchestra-checker.md` | planner の予算管理された子エージェント。引用された file:line の根拠だけを確かめる |
| `skills/run/` | 手順書本体と、必要なときに読む参考資料(`authoring`、`gates`、`isolation`、`config`、`programme`、`external-executors`、`poc-findings`、`verification`、`tools`) |
| `skills/setup/`、`skills/cleanup/`、`skills/line/` | 付属のスキル |
| `tools/agent-exec` | `agent-exec` CLI の起動スクリプト。初回に `tools/agentexec/` をビルドし、保存したバイナリを実行します |
| `tools/agentexec/` | `agent-exec` CLI(Go): route、dispatch、gate、isolate、shelf、wave、`plan verify`、status、telemetry、版を固定して管理する実行役バイナリ(pi と herdr)と形式ツール(`tools install`)、herdr と Orca の対話ホストなど |
| `hooks/` | ルーターの注入、ターン規模の検知、ワーカーの VCS・作業ツリー・lease の防護、Opus 汎用サブエージェントへの通知、worktree の後片付け、帯の表示、ボードへの書き込み |
| `dashboard/dashboard.html` | ボードのページ（表示のみ）。`/orchestra:board` が claude.ai の Artifact として公開します |
| `types/index.d.ts` | mod の状態の契約 |
| `examples/orchestra.yaml` | 設定のサンプル |

ファイルごとの詳細: [`docs/components.md`](docs/components.md)

## 関連資料

`docs/` 配下は英語、`feedback/` は日本語です。

- [`tools/agentexec/verify/wave-scheduler/README.md`](tools/agentexec/verify/wave-scheduler/README.md) — 試作例。wave のスケジューラを、これらの手段で検証したことと、従来の方式との比較(英語)
- [`docs/design-notes.md`](docs/design-notes.md) — ゲート、worktree による隔離、stash の代替、worktree の lease がなぜあるのか、それぞれのきっかけになった事象
- [`docs/components.md`](docs/components.md) — エージェント、スキル、ツール、フックそれぞれの詳しい役割
- [`docs/status-file.md`](docs/status-file.md) — マシン全体の状態ファイル `~/.local/state/claude-orchestra/status.json` の置き場所、書き込まれる時機、すべての項目
- [`docs/poc.md`](docs/poc.md) — PoC の測定結果と外部実行系のモデル比較
- [`feedback/`](feedback/) — 日付ごとの利用状況の振り返り
