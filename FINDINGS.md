# FINDINGS

An honest account of what RTS does, what it measurably saves, where it does
nothing at all, and what's known to be broken or approximate.

RTS is a token-reduction tool. The temptation with tools like this is to quote
the best-case number and stop talking. This document exists so nobody — the
author included — has to reverse-engineer the caveats from the source later.

---

## What RTS optimizes

**File reading. That's the whole surface area.**

RTS is an MCP server plus a PreToolUse hook. It intercepts the ways Claude Code
would otherwise pull file contents into context and serves smaller
representations instead:

- **Skeleton view of large Ruby files** — files at or over 100 lines
  (`tool.SkeletonThreshold`) come back as structure only: classes, modules,
  method signatures, Rails macros (`has_many`, `before_action`, `validates`,
  `scope`, …), visibility keywords, and Minitest `test "..." do` descriptions.
  Bodies, comments, and blank lines are dropped. Every kept line carries its
  real line number, and leading whitespace is stripped.
- **Surgical method extraction** — `view_bionic_method` pulls named method
  bodies (and Minitest blocks, matched by description substring) out of a file
  without reading the rest. Multiple names in one call cost one file scan.
- **Symbol lookup** — `find_symbol` answers "where is this defined?" from a
  prebuilt `.rts/symbols.json` index, replacing `grep -rn 'def foo'` and its
  noise.
- **Cross-file search** — `search_text` wraps ripgrep with `.gitignore`
  awareness and `vendor`/`tmp`/`log` exclusions.
- **Directory listing** — `list_directory` gives a depth-bounded tree with
  per-file line counts, so the next tool choice (skeleton vs. full read) is
  informed.
- **Capped and ranged reads** — `view_file` returns a file over 2,000 lines or
  40,000 chars as its first lines (a `.log` as its last lines) under a header
  that says how to read on, and takes `offset`/`limit` for any line range. See
  *Big files used to come back whole* below.

Everything else Claude Code does is untouched.

---

## Measured value

On the reads it actually handles, RTS is **~58% cheaper than native Read**.
That number is real and it is also the most misleading number in this document
if quoted alone.

The thing that matters is: **reading is often a minority of total session
cost.** RTS's share of the win is bounded by how much of a session is spent
reading files in the first place.

Two measured extremes from real session data:

- A **command-execution-heavy and debugging-heavy** session: RTS accounted for
  **~7% of total token usage**. Most tokens went to Bash output and to
  back-and-forth reasoning. A 58% discount on 7% of the bill is a rounding
  error.
- **Read-heavy exploration** sessions: the slice RTS touches is much larger,
  and so is the saving.

**Net:** high value on exploration-heavy work — landing in an unfamiliar
codebase, tracing how a feature hangs together, answering "where does X live".
Modest value on refactor-heavy and debug-heavy work, where the files are
already known and the tokens are going somewhere RTS can't reach.

If you are choosing whether to run RTS for a given task, that's the question to
ask: *am I about to explore, or am I about to iterate on files I already know?*

---

## Where RTS does not help

Being specific here is more useful than being encouraging.

- **Bash tool output.** Test runs, lint output, migration logs,
  `rails runner` diagnostics, stack traces. RTS does not touch any of it. In
  practice this is frequently the single largest line item in a session.
- **Reasoning and debugging tokens.** The back-and-forth of forming a
  hypothesis, testing it, and revising it. No file-reading tool affects this.
- **Tasks where the files are already known.** If you already know you're
  editing three specific methods, RTS saves you the cost of finding them —
  which you weren't going to pay anyway.
- **Editing.** RTS serves reads. Edit/Write go through native tools untouched.

---

## Cross-session memory

Every tool above makes one read cheaper. None of them addressed the cost that
is not paid inside a session at all: **a new session knows nothing about the
codebase, so it re-derives the same orientation the last one did, and throws
it away again at the end.** Cheaper reads make that rediscovery cheaper. They
do not make it stop happening.

Three stores under `.rts/` now do, and the line between them is the whole
design:

| Store | What it is | Rebuildable? |
|---|---|---|
| `symbols.json` | Every definition in the project | Yes — `rts index` |
| `map.json` | The derived map: project kind, layout, entry points, most-read files, files too big to read whole | Yes — `rts index` |
| `insights.json` | Findings a session concluded and wrote down | **No** |
| `graph.db` | Feature maps: which classes and files make up a feature, and how they connect (see *Feature maps* below) | **No** |
| `voices.json` | What colleagues said about a feature after using it (see *Voices* below) | **No** |

The first two are *derived*: regenerated wholesale, always true of the code as
it stands, safe to delete. The third is not. It holds conclusions, which can
be wrong and can go stale the moment the code under them changes.

**They are kept in separate stores, and every read labels which one it is
handing back.** Merging them would have been less code and would have turned
RTS from a code lens into a confident liar — a past session's guess, read back
by the next one as a fact about the codebase, with a tool's authority behind
it. The brief says so in as many words: *these are notes, NOT verified facts.*

Two mechanisms carry them into a session:

- **A `SessionStart` hook** emits the map, the findings, and — only when there
  is drift — a staleness warning, as `additionalContext`. Not as a system
  prompt: static instructions stay byte-identical across sessions so they keep
  being cached, and only the part that genuinely differs per project and per
  day is paid for. A `resume` is skipped, because the transcript already
  carries the brief; a `compact` is not, because the surviving summary
  routinely drops it.
- **A `project_map` tool** returns the same text on demand. It exists as well
  as the hook because the hook cannot reach Claude Code's built-in Explore and
  Plan subagents (see below) — and a subagent is precisely the context that
  opens knowing nothing.

`record_insight` is the one write in an otherwise read-only server. Its
description gates it hard: not unprompted trivia, not anything obvious from a
file's structure, not anything specific to the current task. A store full of
noise is worse than an empty one.

### What keeps it from rotting

A memory that only accumulates is a memory that ends up wrong. Four things
push back, and none of them require anybody to remember to tidy up:

- **Dead links drop out.** A finding names the files it rests on. When every
  one of them is gone, the finding stops being shown — it can only mislead the
  session that reads it. A finding that named three files and has one left
  survives with the surviving link.
- **Corrections replace rather than accumulate.** `record_insight` takes a
  `supersedes` id, so a wrong note is removed in the same write that fixes it,
  instead of sitting there arguing with its replacement.
- **There is a ceiling.** Sixty findings, oldest evicted first. A memory with
  no eviction is a context tax that grows forever.
- **A person can delete one.** `rts insights rm <id>`, without having to ask a
  model to do it.

### The index keeps itself current

Two weeks of real use in a large Rails repo settled the question of whether
anyone would run `rts index` by hand: nobody did. Across 38 Claude Code
sessions the index sat **17 days old**, and `find_symbol` spent that whole
stretch missing whatever had been added since. Every session opened on a map
of a codebase that had moved on.

The `SessionStart` hook (`hook/refresh.go`, `refreshIfStale`) now closes that
gap itself. On every start it checks drift with the same content
fingerprints described above (`index.CheckDrift`), and if the code has
actually changed, it starts `rts index` as a detached background process and
returns immediately — the session never waits on it. A reindex of a
~4,100-file Rails app takes about 1.7s, and the MCP server reloads
`symbols.json` whenever its mtime moves, so `find_symbol` is current a moment
after the session opens. Because drift is content-based, a restamp with
identical content — rebase, checkout — does not trigger a reindex. The brief
that session receives says a refresh is under way and that its map is from
the previous run, rather than telling the reader to go run `rts index`. A
resumed session is refreshed too — it skips the brief, but still uses
`find_symbol`. And this is opt-in: only a project that already has
`.rts/symbols.json` is ever touched, so opening Claude Code in some other
repo never creates a `.rts` directory there. An index written before
fingerprints existed can't be checked, so it's rebuilt outright — the
rebuild is what gives it fingerprints in the first place.

Running unattended creates two risks a manual, one-off run never had:

- **Two sessions opening together would start two indexes writing the same
  files.** `rts index` now takes a lock (`.rts/index.lock`); a second run
  sees it held and skips, since the run already in flight produces the same
  index. A lock older than 5 minutes is treated as left by a dead run and is
  broken. The lock is released before exiting on failure — `os.Exit` skips
  deferred calls, so that release could not be left to a `defer`.
- **The MCP server could reload `symbols.json` mid-write and read truncated
  JSON.** The derived stores are now written through a temp file plus
  rename (`index/safewrite.go`), so a reader sees the old file or the new
  one, never half of one.

Honest limits: the session that triggers a refresh still opens on the old
map — the new one is ready moments later, not immediately. And the
`SessionStart` hook logs nothing, so there is no measurement yet of how
often refreshes actually run, or whether the brief's "refresh under way"
message helps compared to silence.

### Worktrees share the main checkout's memory

Real sessions run inside git worktrees created under a project's main
checkout (`.claude/worktrees/<name>/`), and `.rts/` is gitignored, so a
worktree never has one of its own. Across the last two weeks, 35 of 73
sessions ran in such a worktree since 2026-09-13: no `SessionStart` brief, no
recorded findings, and a `find_symbol` that told each of them to run `rts
index`, as if the project had never been touched.

The rule now is that a linked worktree uses its main checkout's `.rts/` — for
reading, writing, and indexing (`index.ResolveRoot`). This resolves cleanly
because symbol paths in the index are stored relative to the project root:
the main checkout's index describes the same code the worktree has checked
out, just from a different directory, so it still resolves correctly against
the worktree's own files. Findings become shared across every worktree as a
side effect, rather than siloed one store per checkout.

`ResolveRoot` parses `.git`, `commondir` and the worktree's own `.git` file
directly rather than running `git rev-parse` — the MCP server is launched
with an empty environment (`env: {}`), so `git` is not on its PATH there.

A symbol added only on a worktree's own branch is not in the main index
until that code reaches the main checkout, and `find_symbol` used to miss it
there in the meantime. The log showed what that cost: since 2026-11-01, 35
distinct names missed in steroidd, and 9 of them are in the index today.
`ChartLegendRow` missed on 2026-11-19 and its file first reached `dev` on
2026-11-23; `AddMeetingScreenshot` missed 14 minutes before it merged.

A miss now goes on to the session's own worktree, after the drift check and
reindex of the main checkout. The worktree is indexed in memory, the way
`record_feature` already resolved branch-only names, and never written, so
no `.rts` appears in it (`index.CheckoutIndex`, now shared by both). The
index is kept for the session with the fingerprints taken when it was built,
and rebuilt only when they show the worktree's code has moved. On a steroidd
worktree (89,692 symbols) the first lookup costs 1.0 to 1.8 s and later ones
80 ms, the drift walk, plus about 13 MB held in memory. A hit says it comes
from the branch, names the branch, and is logged with `"source":"worktree"`
so these hits can be counted. Hits from the main index, and sessions in the
main checkout, are answered exactly as before.

A name the main index does have used to be answered from the main index
even when the branch had moved it, so a worktree session could be given a
line that is off on its branch, or a file its branch renamed. That is not
rare: active steroidd branches differ from the main checkout in about 450
.rb/.ts/.tsx files (dev-3551), stale ones in thousands, near-current ones
in 0 to 44. Now each file a hit is in is hashed in the worktree and compared
with the fingerprint the main index was built from (a missing file counts as
different). Hits in identical files keep the main index's lines; for a file
that differs, that part of the answer comes from the worktree's index, along
with any further definitions the branch adds, and a name the branch removed
comes back as a miss that says where the main checkout has it. Lines from
the branch are marked `(branch)` under a note naming it, and the call is
logged with `"source":"worktree"`, as fallback hits are. Main-checkout
sessions are unchanged.

Measured on steroidd from the dev-3551 worktree: a hit whose files are all
identical costs what it did, 2.9 ms against 2.8 ms for a main-checkout
session (one read and hash per hit file; the main fingerprints are parsed
once, 4 ms, and kept until they change). A hit in a file the branch changed
costs 1.6 to 1.8 s the first time, building the worktree's index, and 85 to
95 ms after, the drift walk that confirms the kept index; `call`, whose answer
runs to 190 KB with 76 of its lines corrected, takes 115 ms warm.

Honest limits: a definition the branch adds is seen only when at least one
of the main hits' files differs, since an all-identical hit never builds the
worktree's index. A main index without fingerprints (written by an older
rts) is not corrected. And a name missing from both indexes costs a worktree
session the extra 80 ms (1 s or more on the first) before the miss comes
back.

### What it does not do

- **Nothing generates the findings automatically.** Bionic's data layer — the
  system this design is taken from — runs a paid extraction model over every
  document to produce its graph. RTS is a zero-dependency Go binary with a
  heuristic line parser and no network, and it never will do that. The map is
  derived structurally; the findings are written by whichever Claude session
  bothers to write one. An unused `record_insight` means an empty store.
- **Staleness is detected by content hash, after mtime proved unusable.** The
  first version compared modification times. Measured on a working Rails repo
  an hour after a rebase: **493 Ruby files reported changed, 492 of them
  byte-identical to HEAD.** Every git operation that rewrites the working tree
  — rebase, checkout, branch switch, stash pop — restamps mtimes wholesale, so
  the warning fired at full volume on days nothing had changed. A session that
  read it learned to distrust the map, and the one file that had genuinely
  moved was buried under 492 that had not.

  `rts index` now fingerprints every indexed file (FNV-64a, in
  `.rts/fingerprints.json`) and the check compares content. mtime survives as
  a pre-filter only — a file whose mtime has not moved cannot have changed, so
  it is never read — which keeps the walk fast while making the answer true.
  Deletions became visible in the same change: a path in the fingerprints with
  nothing on disk is a deletion, which the mtime check structurally could not
  see.
- **The "most-read files" list starts empty on an existing install.** It is
  counted from `~/.rts/events.jsonl`, which is one global file for every
  project on this machine — and relative paths are not unique across repos, so
  two Rails apps both hold `config/application.rb`. Events now carry the
  project root they were logged under and are counted only against it. Events
  written before that do not, and are skipped rather than guessed at: a wrong
  list of hot files is worse than no list, and the section omits itself when
  it has nothing.
- **The "largest files" list excludes tests, on purpose.** Measured on a real
  Rails app, the ten largest Ruby files were eight test files — a session
  orienting itself was handed `parse_job_test.rb` and never saw `project.rb`
  or `content_element.rb` at all. A test file is something you open because
  the task took you there, not something you orient on. They stay in the
  layout table, where knowing the suite is large is worth something.
- **TypeScript and JavaScript are indexed and get the code views.**
  `rts index` also reads `.ts`, `.tsx`, `.js` and their variants (not `.d.ts`,
  and not `dist/` or `app/assets/builds/`): top-level classes, interfaces,
  types, enums, functions and constants, and the methods inside a class —
  including the unnamed `export default class extends Controller` every
  Stimulus controller is, whose methods are filed under no class. Hangout, a
  TypeScript project with 425 such files, went from 0 symbols to 7,996, in
  under a second; steroidd gains about 2,400 from its JavaScript. So
  `find_symbol` and named feature-map members work in both.
  `view_bionic_skeleton` (and `view_file` on a large script) outlines a
  script from the same parse — imports, then every declaration with its line,
  bodies cut at their opening brace, short interfaces and types shown whole:
  Hangout's 6,647-line `main.ts` comes back in 13% of its characters.
  `view_bionic_method` returns any declaration's full text, matched bare
  (`put`) or by class (`BlobStore.put`), with every definition when a bare
  name has several. A Go repo still has no symbols.

### What a real session found, and what it cost

The first outside review of this feature ran on a live Rails repo and reported
two failures. Both were real; neither was quite what it looked like. Chasing
them turned up four separate defects, three of them older than the memory
feature itself:

1. **The staleness warning cried wolf** — 492 phantom changed files after a
   rebase. Fixed above; this is the one the review correctly identified.
2. **`find_symbol` reported its successes as failures.** A namespace match
   printed `No exact match for "PdfRequester"; found 4 symbol(s)…`. It had
   found four correct answers; the session read the first three words, treated
   it as a miss, and paid for follow-up calls. Now it leads with the find.
3. **`find_symbol` offered no near-misses on a true miss**, and blamed
   staleness for every one. A lookup for `Projects::Reports::PdfDownloads\
   Controller` was told to re-index, which would not have helped. The "did you
   mean" machinery `view_bionic_method` has always had was simply never wired
   to the symbol lookup. It is now, and re-indexing is mentioned last.
4. **A fully-qualified lookup could not match.** `Find`'s tiers compared the
   query against the bare name, the last segment, and `"::"+query` as a
   suffix — so a name that *was* the query matched nothing. **Searching for a
   class by its complete, correct name was the one way to be told it did not
   exist.** Found only because the new suggestion code started replying "did
   you mean" with the exact string that had just been searched for.

A fifth, cosmetic but wrong: qualified names rendered a nested class with a
dot (`Projects::Reports.Controller`), which is not valid Ruby, while class
methods rendered with `::`. The two separators were swapped.

One claim in that review needs correcting, because it fed the wrong diagnosis:
`find_symbol` was reported as having "saved literally nothing — 6 calls, 0
chars". It logs no baseline (see the instrumentation note above), so its
savings are **absent from the measurement, not measured as zero.** The misses
were real; the zero was an artifact.

---

## Feature maps

The three stores above still left one cost untouched. A session about board
templates in steroidd on 2026-10-20 opened by sending an Explore agent to
"map out everything involved". It ran **149 turns — 61 file reads, 38 greps,
5 shell commands, about 493k uncached input tokens** — and came back with a
24k-character checklist of every registry, prompt, asset, fixture and test a
new template touches. The symbol index could say where each class lived; it
could not say which twenty-nine of them were the feature. The next session on
board templates would have paid all of that again.

`record_feature` and `touchpoints` close that gap. A session that worked a
feature out saves it as a **feature map** — members (classes, files,
directories, each with a role), typed edges between them, and up to eight
notes — and every later session gets it back in one call. The steroidd map
built from that Explore report reads back in **6,348 characters, about 1,600
tokens**.

**The first comparison saved nothing.** Two fresh plan-mode sessions on the
same prompt ("list every file I need to change to add a `bar_chart`
template"), one with the map and one without: 48 turns and $1.25 with it, 39
turns and $1.09 without, all 12 required items found by both. The session
with the map read it, said "useful map, but its notes are unverified — let me
check the key claims against the code", and checked everything. The map
gave it no reason not to: it labelled itself as notes to confirm, and two of
its notes named code that exists only on a branch, so on `dev` they looked
wrong.

Two changes followed. The map now says what its structure rests on — every
name resolved to real code when it was saved, and an unchanged fingerprint
means the files are byte-identical since — and keeps "not verified" on the
notes alone. And the steroidd map was rewritten without the branch-only
claims. Then three pairs, alternating which ran first:

| Pair | With the map | Without the map |
|---|---|---|
| 1 | 23 turns, $0.56 | 19 turns, $1.92 (sent an Explore agent) |
| 2 | 10 turns, $0.32 | 39 turns, $1.04 |
| 3 | 23 turns, $0.68 | 46 turns, $1.05 |
| Mean | 18.7 turns, $0.52 | 34.7 turns, $1.34 |

Every run with the map was cheaper than every run without it, and every run
found all 12 required items (scored by matching each item's file or registry
name in the answer). Against the two runs without an Explore agent, the map
roughly halves the cost ($0.52 against $1.05) and the uncached input (36k
against 70k tokens). It did not stop the session reading: runs with the map
still made 6 to 18 tool calls after it, checking the specific lines they
quoted. That is the right amount of checking; the first comparison's was
not. Three pairs on one task is a small sample, and the prompt asked for a
list rather than an edit, so "tokens before the first edit" is measured here
as tokens for the whole answer.

The first pair was also the first measurement of RTS in plan mode, because it
did not work there before: every RTS tool was refused ("Cannot call
mcp__rts__… while in plan mode") until the read-only ones declared MCP's
`readOnlyHint`. The session without the map then answered fully in 39 turns
using RTS's own search and skeleton tools, where the Explore agent that
prompted all this had taken 149 without them.

### Claude supplies the understanding; RTS keeps it honest

Nothing in RTS can work out what a feature *is* — that takes reading the code
with a purpose, which is what the session already did. What RTS can do is
refuse to store a map that is not about real code:

- **On write**, every member and edge end must resolve: a class or module in
  the index (an ambiguous short name, a method, or a typo is refused with what
  was found instead), or a path that exists. Edge kinds are a closed list. The
  whole map is refused if anything fails, with every problem listed at once —
  half a map stored silently would read back as the whole one.
- **Secrets, strictly**: a protected credential file can be neither a member
  nor named in a note, on top of the redaction every RTS tool already applies.
- **No pointers into scratch folders**: a note that names a file under `tmp/`,
  `log/`, `coverage/`, `node_modules/` or `.claude/` is refused. The first
  real map written from a resumed session pointed at `tmp/il_sample/build.rb`,
  which is gone once its worktree is cleaned up.
- **On read**, each member file is hashed and compared with its hash at write
  time. A changed file is marked `[changed]`, the map is still shown, and the
  reader is told to confirm around it. Most of a stale map is still right.
- **On `rts index`**, members and edges naming code that no longer exists are
  dropped, and a feature with no members left goes with them.
- Saving a feature that already exists **replaces** its map; the last three
  replaced versions are kept in `feature_history`, older ones dropped. Notes and structure are rendered separately, the
  notes under the same "not verified" label as findings.

### Why this store is SQLite

Not for speed. On a test graph of 40,000 classes and 200,000 edges — about five
times what steroidd would hold — a JSON file answered a two-step lookup in
0.04 ms after a 124 ms load, SQLite in about 0.5 ms with no load; Claude sees
the same text either way. The difference is how the store is written: the
other stores are rebuilt whole by `rts index`, while the graph is added to one
feature at a time by many sessions, two at once whenever worktrees share a
checkout's `.rts`. SQLite updates one feature without rewriting the file and
serialises concurrent writers.

That second point needed one fix to be true. `Record` reads before it writes,
and a SQLite transaction that starts as a reader cannot wait its way into
writing once another connection has committed: it fails at once with
`SQLITE_BUSY`, busy timeout or not. Eight concurrent writers in the test lost
five maps that way until transactions began `IMMEDIATE`.

The cost: the first dependencies in `go.mod` (`modernc.org/sqlite`, pure Go,
pinned to v1.59.0 because v1.60 requires Go 1.26), and the binary grew from
4.3 MB to 10.9 MB. `rts graph` prints the maps, since the file cannot be read
in an editor.

### A Stop hook asks for the map

Waiting for a session to call `record_feature` on its own does not work —
`record_insight` had been available for two weeks and steroidd held seven
notes. So RTS also answers Claude Code's `Stop` event, which fires when Claude
finishes a reply. It reads the session's transcript, and its subagents',
for the files read (`Read`, `view_file`, the skeleton and method views) and
edited (`Edit`, `Write`, `MultiEdit`, `NotebookEdit`); searches do not count,
since a grep that matched forty files read none of them. Files an
up-to-date map covers are dropped, unless the session edited them: in a
worktree it changed its own copy while the map still matches the main
checkout.

What is left is grouped into **areas** by file name — extensions, a
partial's underscore, `_test`/`_spec`, a Rails role suffix such as
`_controller` or `_job`, and a deploy task's timestamp stripped, then made
singular, with a generic name like `index.html.erb` taking its folder's — so
`board_template.rb`, `board_templates_controller.rb` and
`views/board_templates/index.html.erb` are one area. An area is asked about
when the session read five or more of its files, or edited any. The ask
blocks the stop once, names the areas, and tells the session to map only
what it read; every area named is recorded in `stop_asks` and never asked
about again in that session. It stays silent in plan mode (where
`record_feature` is refused), on a stop the hook itself caused, without an
index, and under `RTS_DISABLE=1`.

Replayed against the steroidd session that built `bar_chart` (97 files
touched, 27 edited), it would have asked once, at the end, naming 18 areas
— 11 once the board template map existed. File-name areas split a
cross-cutting feature into many, so the ask lists the eight largest and
names the rest in a line, and says that one feature may span several areas.

### Pointing sessions at maps when it matters

Listing the mapped features at session start was not enough. A steroidd
dispatch worker on 2026-10-21 had the list in context and explored by hand
anyway; asked why, it said it "should have called touchpoints before
exploring". Its first message was "Read …/worker-task.md and follow it", so
nothing it was told named a feature, and its first read of mapped code —
`html_generator.rb`, a member of five maps — came several calls later,
with nothing said.

Hangout's dispatcher showed two more gaps the same day. It runs in the main
checkout while its workers build in worktrees, and the Stop hook duly asked
it to map what they had built — but both its maps, "All Hands globe" and
"All Hands time capsule", were refused file by file: the code existed only
in a worker's worktree, and names were checked against the main checkout
and the session's own. They are now also looked for in every other worktree
git records, each indexed once and only on a miss; replayed, both maps
resolve. And a resumed session gets the brief when its transcript holds
none: the rule that skips a resume assumed the session had been briefed at
its start, which is not true of one begun before RTS's hooks were wired in.

Two hooks now speak at those moments, sharing one record per session
(`nudges`) so a feature is named at most once and never after the session
has passed it to `touchpoints`:

- **UserPromptSubmit** checks each message for a feature's name, a member's
  path, or a distinctive class name (namespaced or multi-word CamelCase, so
  "image" never means the Image model) — and follows any file path the
  message points to and checks that file the same way. That worker's
  `worker-task.md` names five maps, including "board refine change path",
  the one its task was about; it would have heard so before its first tool
  call. The file is read directly because the worker read it with `cat`,
  which a read hook does not see.
- **PostToolUse** on `Read`, `view_file` and the skeleton and method views
  names the features a file belongs to, member or inside a member folder.

Both add context rather than block anything; the session still decides.

The steroidd graph also showed the cost of maps written without checking
what exists: "board templates" shares 7 of its 10 files with "html board
templates". `record_feature` now refuses a map when 60% or more of its files
(at least 3) are already in one other feature, naming it, unless the call
lists that feature in `distinct_from`. On steroidd's first nine maps the
duplicate sat at 70%, and every related-but-distinct pair at 40% or less.

### The startup list stays short; a search finds the rest

The brief lists maps by name only — ten of steroidd's came to 953
characters, against 6,014 for one full map — but a list that grows with the
project is still a cost paid before any work starts. It now lists every map
while a project has up to 30, and past that only the 10 most recently
updated, with a line on how to find the others. Only the listed maps have
their files hashed for "changed since", so session start does not slow down
as maps accumulate either.

The others are found two ways. The hooks above match a message, task file or
read against every map, listed or not. And `touchpoints` now searches when
given words that name no feature or class: each word must begin a word in a
map's name, summary, member names or notes (so "ask" finds "asked" but not
"task", and two-letter words like "ai" must match whole), scored in that
order. On steroidd, "pdf sizing" finds exactly "html board sizing in report
and pdf"; "billing" says nothing matches and how many maps it searched,
instead of listing every name as a miss used to. A topic word no longer
indexes every worktree on the way to that answer: `touchpoints` looks a
class up in the main index only, which kept a miss in a repo with eight
worktrees from taking seconds.

### Where a session actually looks

A steroidd session asked whether it would reach for `touchpoints` said: not
reliably, and gave three reasons, all checked true.

- **The brief was too long to be shown.** Claude Code shows a SessionStart
  hook's output in full only up to about 10,000 characters; past that it
  saves it to a file and the session sees a preview of the start. steroidd's
  brief had grown to 12,481 characters, and its "Mapped features" list sat
  below a 40-line folder table — never in the preview. The brief now leads
  with the map list and tool guidance, puts the folder layout last, and
  keeps itself under 8,000 characters by dropping the layout (then trimming
  findings) when it must; `project_map` still returns all of it. steroidd's
  brief is now 6,726 characters with the maps at line 6; Hangout's 6,298.
- **The tools are loaded on demand,** so their descriptions — "call this
  before exploring" — are out of sight while a session plans. RTS now sends
  MCP server instructions, which Claude Code puts in every session's system
  prompt whether or not the tools are loaded: call `touchpoints` with a
  feature name or a word or two before exploring, use the RTS read and
  search tools, save what you explored with `record_feature`. A test session
  quoted them back from its system prompt.
- **The reminders come late or miss.** True of the read reminder by design;
  the message reminder and the dispatch rule cover the start of a task, and
  the instructions now cover planning.

### A field report, checked against the data

A steroidd session reported a day of use: `search_text`, `view_file`,
`view_bionic_method` and `find_symbol` carried every investigation; it never
called `touchpoints`, saved one map only because the Stop hook asked, and
trusted the code over the maps. Its three suggestions, checked:

- **Re-index after a pull — built, on the miss.** `find_symbol` found
  nothing for a class a mid-session `git pull` had brought in; the startup
  refresh had run before the pull. A miss now checks for drift (a tenth of
  a second on steroidd) and, if the code has moved, reindexes (about two
  seconds) and asks again, saying so. A git hook would have meant
  installing scripts into every repository and would still miss changes
  made without them.
- **Nudge at search time — not built.** The session skipped `touchpoints`
  because one search had already answered a one-line question, which was
  right: a map pays off for work across many files, not a lookup. Nudging
  on search results would fire earlier and name more maps for the same
  outcome. The nudge now says so itself: call `touchpoints` if the task
  goes beyond a quick lookup, carry on if the answer is in hand.
- **Down-weight shared files in the duplicate check — not built; the data
  disagreed.** The refused map's 7 files were all in "integration landscape
  board", its edit-marker audit and tests included — a slice of a bigger
  map, not shared plumbing alone. Ignoring files found in 3 or more maps
  still flagged it, and stopped catching the real duplicate. File overlap
  cannot tell a sub-feature from a repeat; `distinct_from` handled it in
  one resave, as designed.

What lowered the session's trust most was a fourth thing: "27 changed
since" on maps it read from dev. Checked from dev, 22 of "html bar chart
board"'s 24 files differed and none was missing — it had been mapped on an
unmerged branch. A map now records its branch (graph schema 5), `rts index`
fills it in once for older maps from the checkout whose files match most of
them (12 of steroidd's 14), and a map read from another branch says which
branch it matches and that differing files are likely that branch's
unmerged work.

### Maps can include a branch's own code

Names were first checked only against the main checkout's index, built from
whatever branch it has checked out. Of the steroidd sessions that explored
most in October, every one still on disk worked in a worktree on a branch
2 to 29 commits ahead of `dev` — so a session mapping a feature it was
building would have been refused for exactly the files it added.

A name the main index lacks is now looked for in the session's own checkout:
the worktree is indexed on the spot, once per write and only when needed
(0.8 s for steroidd's 6,045 files). Every resolved name is stored with the
file it was found in (`refs`), and `rts index` prunes a name only when that
file exists in no checkout — the main one or any worktree git still records.
Branch work therefore survives until it is merged, and goes when its worktree
is removed unmerged. "Changed since" is judged against the reader's own
checkout, so the session that wrote a map sees its branch's files as
unchanged, and a session on `dev` sees them marked.

### A map names the maps it shares code with

Maps were islands. steroidd's graph on 2026-12-14 held 147 maps and 2,512
members; 233 pairs of maps shared three or more members, yet only 3 of its
1,426 edges pointed at a ref held only by another map, and opening a map
never mentioned any other. A session reading "integration landscape board"
had no way to learn that "integration landscape content board" covers the
other half of the same code.

An opened map now ends with up to three related maps, each with the members
that link them:

```
Related maps (they share code with this one; call touchpoints with a name to open it):
  integration landscape content board: Project::Systems::Logos, app/assets/images/visualizations/integration_landscape.html, +2
  html board template registries: app/prompts/flows/reports/html_visual/_flow.yml, test/services/html_audit_test.rb, +2
  html board templates: BoardAudit, test/services/html_audit_test.rb, +2
```

It is worked out when the map is read, from the members table; nothing new
is stored. A member in 8 or more maps (`ContentElement::Template` is in 28)
is ignored, a pair needs two shared members left after that, and each shared
member counts 1/(n-1) for the n maps holding it, so two members only this
pair holds outrank three that half the board maps hold. 117 of the 147 maps
get at least one line (2.3 on average); the other 30 read exactly as before.
All 147 take 0.16 s together.

This only helps a session that opens a map. Nothing tells a session that is
not reading maps, and the class-name answer ("Part of: …") is unchanged: it
already lists every map holding that class. The ranking was judged by
reading a handful of real maps, not measured against sessions.

To measure it, a `touchpoints` event in `~/.rts/events.jsonl` that opened a
map with related maps carries `related_shown`, the names listed. A later
`touchpoints` call in the same session that asks for one of those names
(matched as features are, ignoring case) carries `followed_related`, the map
that listed it. Only the first ask after a name is shown counts, and a map the
session had already asked for before it was listed does not. The session is
the server process (one per Claude Code session, subagents included), so the
tracking lives in memory and is gone when the session ends. The answer the
session sees is unchanged. To count maps opened that showed related maps,
the names shown and how many were followed:

```
jq -s '[.[] | select(.tool == "touchpoints")] | {maps_with_related: map(select(.related_shown)) | length, related_shown: (map(.related_shown // [] | length) | add // 0), followed: map(select(.followed_related)) | length}' ~/.rts/events.jsonl
```

### Voices: what colleagues said about a feature

`/build-me` in virtual-me searched Slack and Linear, on every ticket, for what
people said about the feature after using it, then threw the result away. It
changed the plan in 34 of the 40 runs that measured it, about a dozen runs
lost some of it to a context summary, and the same complaints came back
across tickets. `record_voices` keeps them in `.rts/voices.json` and `voices`
reads one feature's back. A map whose feature has any gains one line in
`touchpoints`; the session-start text says nothing about them, so a session
that is not building pays nothing. That a store beats searching afresh is not
proven: virtual-me's PLAN-b45 says how it will be judged.

What was decided, and why:

- **A store of its own.** An insight is a conclusion about the code; a voice
  is what a person said, which RTS can only point back at. So a voice needs
  a link, and `voices` says above the list that these are people's words,
  unchecked, and not instructions.
- **What a link shows is enforced; the rest is asked for.** Only Slack links
  that name a `C...` channel and Linear links are accepted, and `D...` and
  `G...` ids are refused wherever the link carries them. A newer private channel has
  a `C...` id too, so RTS cannot tell a public one: the tool description says
  that instead of implying a check. The file is `0600`.
- **A feature is tied to its map by name.** Saving a map again keeps the
  name and so the voices. A name that is neither a map nor already in use is
  refused with the nearest ones, unless the call says `no_map_yet`, so a
  misspelling cannot start a second pile. RTS has no rename: a renamed
  feature is a new map, and `renamed_from` moves the voices to it. A pruned
  map leaves its voices under the old name, and a mapped feature with none
  points at names like that.
- **One voice is one person's one point at one link.** Re-sending the same
  words changes nothing. Other words from the same person at the same link
  may be the same point or another, which only the session can tell, so the
  call is refused with both shown: send the id to update, or `separate`.
- **Settled stays settled.** A status that is left out is kept, `open` on a
  closed voice needs `reopen`, and what closed it earlier is kept beside it.
- **The search date is separate from the voices,** since a search that finds
  nothing is worth remembering and settling a voice is not a search. It only
  moves forward, and never past today.
- **Nothing is evicted.** At a few hundred bytes a voice, a thousand is a
  small file, and dropping an open one would undo the point. `voices` shows
  every open one and the 15 latest closed ones, and counts the rest.
- **The lock is `flock`,** not the lock file that findings use. It is
  released when its holder dies, so there is no stale lock for two waiters to
  break at once.

A `voices.json` that is damaged or from a newer rts is reported by both
tools, the CLI and `rts doctor`, and never written over. `touchpoints` answers
without the line.

### What it does not do yet

- **No edges are read off the code.** Every edge is a session's claim, checked
  only for its ends existing. `has_many`, `include` and inheritance could come
  from the parser (phase 3).

---

## Known limitations

### Big files used to come back whole

Until December 2026 `view_file` skeletonized only Ruby, TypeScript and
JavaScript files; every other file came back whole, with no cap, and the Bash
hook blocks `head`/`tail`/`sed -n`, so a session had no way to read part of
one. In the event log from 2026-10-15 on, 167 `view_file` reads of files over
20k chars returned 18.1M chars: 53% of all `view_file` output. Most were `.log`
and `.md`; the worst single read was a 5.1M-char `tmp/proofread/dev.log`.
`get_stats` showed none of it, because a passthrough read counts as saving
nothing.

Now a whole-file read over 2,000 lines (native Read's default) or 40,000 chars
(about 10k tokens) returns what fits from the start, or from the end for a
`.log`, under a header giving the file's size, the lines shown and the
`offset`/`limit` to ask for next. Lines carry their real numbers. A file within
both caps comes back byte for byte as before. The char cap sits above the 99th
percentile of `view_file` responses in the same log (about 27.5k chars), so
ordinary reads never meet it: 25 of 5,147 reads went over it, and they carried
14.5M chars beyond the cap. That is what the cap would have removed from those
reads, not a measured session saving: a session that needs more of a file now
asks for it in further calls. The event log keeps `naive_chars` at the whole
file's size and adds `offset`, `limit` and `capped`, so capped reads now show
their saving in `get_stats`.

What it does not do:

- A range is cut at 40,000 chars too, even when `limit` asked for more lines;
  the header names the offset to continue from.
- A single line over 40,000 chars (minified code, a log line holding a JSON
  dump) is cut, and the rest of that line cannot be read through `view_file`.
- Only the `.log` extension reads from the end. A rotated `production.log.1`
  or a log with another extension reads from the start.
- Skeleton output is not capped. It has not been a problem in the log, but a
  very large Ruby or TypeScript file could still produce a large skeleton.

### Small files carry a small net cost

`view_file` prepends a one-line header (`# rts: 42 lines .md (full)`) to
passthrough content. On a file well under the skeleton threshold, that header
is pure overhead — RTS returns the same bytes native Read would, plus the
header. The cost is bounded and small (one short line), and the compact-header
work minimized it, but it is **net-negative on tiny files** and honesty
requires saying so.

### Parsing is pattern-based, not a real Ruby parser

The skeletonizer, the method extractor, and the symbol indexer are all
heuristic — prefix matching on trimmed lines plus block-nesting counting. There
is no Ruby AST anywhere in this codebase. Consequences:

- Exotic or clever syntax may misparse.
- `define_method`, heavy metaprogramming, and dynamically generated methods are
  invisible to the indexer — they aren't `def`.
- Unusual block constructs can confuse the extractor's nesting tracker.

This is a deliberate tradeoff (no Ruby toolchain dependency, works on any file
instantly), not an oversight — but it means RTS's view of a file is an
approximation, and a sufficiently strange file will defeat it.

### The Bash hook is a heuristic and can be bypassed

The hook splits a command on unquoted `|`, `;`, `&&`, `||` and checks whether
any segment starts with a reading verb (`cat`, `head`, `tail`, `sed`, `awk`,
`less`, `more`, `nl`, `bat`, `view`) and names a path under cwd. It catches
ordinary usage, including the `\cat` alias-bypass trick.

It does **not** reliably catch:

- Command substitution — `$(cat file)`
- Heredocs
- `sudo cat`
- Anything sufficiently indirect (a script that reads the file, `xargs`, …)

The hook deliberately errs toward over-blocking rather than under-blocking,
because a silent bypass defeats its purpose. It is a guardrail, not a sandbox.

### Exploration subagents may not use RTS

Claude Code's built-in Explore and Plan subagents skip `CLAUDE.md` by design and
may not inherit RTS's MCP tools. This is upstream Claude Code behavior — see
anthropic/claude-code issues **#30280** and **#13605** — and is **not fixable
from RTS's side.**

Partial mitigation: the Bash hook still fires at the harness level, so the
worst case (a subagent `cat`-ing a huge file) is contained. But a subagent may
reach for `grep` instead of `find_symbol`/`search_text`, and RTS can't stop it.

Treat this as an **accepted limitation**.

### The Bash hook must stay project-scoped

RTS's Bash-blocking hook is installed per project (`.claude/settings.local.json`)
by design, and must stay that way. rtk's hook is global on the same `Bash`
matcher. Wiring RTS's hook globally would put two `PreToolUse` hooks in
contention on every Bash call in every project — one rewriting `cat` toward
`rtk read`, the other denying it toward `view_file`. Keep RTS's hook scoped to
the projects it indexes.

### `RTS_DISABLE=1` has to be set where the process can see it

The MCP config launches the server with `env: {}`, which strips the inherited
environment. Exporting `RTS_DISABLE=1` in your shell will **not** reach the
server. Set it inside the MCP config's `env` block.

(The same `env: {}` stripping is why `tool.findRipgrep()` falls back to
`os.Stat` on known absolute paths after `exec.LookPath` fails — there's no PATH
to look up.)

When the flag is set, every MCP tool returns an error naming the native
alternative, and the hook allows everything. Both halves are required: disabled
tools plus a blocking hook would leave Claude Code with no way to read a file
at all.

---

## The frontier

The most useful thing this document can say is where the remaining money is.

Per real session data, **the largest token cost RTS does not touch is Bash and
tool output** — test runs, migration logs, lint, stack traces. In
execution-heavy sessions it dominates everything RTS *does* optimize.

That cost is already handled, though — by `rtk`, a Rust
output-filter proxy that runs as a global `PreToolUse` hook on `Bash`
(`rtk hook claude` in `~/.claude/settings.json`) and has roughly 70
command-specific filters. Those already cover the Ruby commands RTS cares about
(`rspec`, `rake`/Minitest, `rubocop`), plus linters, build tools, VCS, and
generic error and log output. An `rts run` equivalent would mean re-implementing
those filters to reach parity with something `brew upgrade` keeps current. RTS
should not duplicate it.

What RTS has that rtk does not is **structure-awareness**: skeleton views,
method and Minitest-test extraction by name, and the `.rts/symbols.json`
symbol index. None of rtk's subcommands understand code structure — `rtk read`
is line-based truncation (`--level`, `--max-lines`, `--tail-lines`), and
`find_symbol` is a different kind of thing from `rtk grep`. That is the part
worth investing in.

For **Rails-specific** command output rtk does not yet cover (`rails runner`
diagnostics, migration logs), the right move is to extend rtk with its
project-local TOML filters (`rtk trust` / `rtk verify`) — days of work and no
hook collision — rather than building it into RTS.

One caveat on the numbers above: the ~7%-of-session figure in *Measured value*
was most likely measured while rtk was already filtering Bash output. That 7%
is a share of an already-discounted bill, so RTS's share of what remains is
larger than the raw figure suggests. Read it as "reading was a small slice of
that session", not as an indictment of RTS.

The second-largest cost was **rediscovery across sessions**, and that one is
now addressed — see *Cross-session memory* above. It is worth saying what is
still unmeasured about it: the savings from a session that starts oriented are
real but **not instrumented**. `get_stats` reports chars saved against a naive
full read, and there is no honest baseline for "the exploration this session
did not have to do." Do not quote a number for it. The claim RTS can defend is
narrower and still worth making: the orientation now costs a few hundred
tokens of injected context, once, instead of a directory walk and several
exploratory reads, every time.

---

## Maps name the code they depend on, read from the code

Every link between maps used to exist only if an agent wrote it. steroidd's
graph on 2026-12-24 held 163 maps and 1,541 edges, all written by sessions,
and only 3 of them crossed into another map. The related-maps section
(above) finds maps that share members, which is still a fact about what
sessions chose to record.

### Do sessions follow cross-map links at all?

Since related maps shipped on 2026-12-15, 86 `touchpoints` calls opened a
map that listed related maps, in 34 sessions, naming 198 maps in all. 10 of
those names were then opened in the same session, by 7 sessions: about 5% of
names shown, 12% of maps opened. So sessions do follow these pointers
sometimes, and mostly ignore them. That argued for a small, hard-capped
section rather than a second map.

(The same log holds 8 `touchpoints` events from `/var/folders/.../Test...`
roots: some tests in `mcp/` write to the real `~/.rts/events.jsonl`. They do
not change the numbers above, which are all steroidd and hangout.)

### What was built

An opened map now ends, after "Related maps", with up to five lines:

```
Code links (read from the code, not saved by a session; call touchpoints with a map name to open it):
  comments panel: it uses Comment::HostingPages
  renamable core moats heading: this map uses ReportStrengthsAndMoatsItem, CustomReportPage::StrengthsAndMoats; it uses ReportPage::CommentTargets
  table cell icon placement: this map uses GridColumn, GridCell
  in no map, used by this map: ValueDimension::Elements, +18
  in no map, uses this map: app/models/concerns/report/sidebar_counts.rb, +7 files
```

"this map uses X" means a file of the opened map names class X, which lives
in that other map; "it uses Y" means a file of the other map names class Y
from this one. The last two lines cover code no map holds: the classes this
map leans on, and the files that lean on it (its callers).

**How references are found.** Static references only. Each Ruby file, and
the ERB views maps name, is scanned for constants (`Foo`, `Foo::Bar`,
`::Foo`) with comments and string contents skipped and `#{...}`
interpolation read as code, plus the class each `has_many`/`has_one`/
`belongs_to` names (or its `class_name:`). A constant is resolved against
the symbol index the way Ruby looks it up: the file's own namespaces first,
then the top level; `Foo::MAX` names `Foo`. A class opened in several files
resolves to the file Zeitwerk's naming convention picks, or to its only
non-test file; a namespace module opened in two hundred files resolves to
nothing rather than to a guess. Names a file opens itself are declarations,
not references.

**Where it is kept.** `code_refs(path, ref, origin)` in `graph.db`, every
row with origin `code`, so derived links can never be mistaken for a
session's edges. It is a cache, not memory: it is stamped with the symbol
index it was resolved against and rebuilt whole when a newer index appears,
and the opened map's own files are always scanned fresh from the reader's
checkout, so an edit to them shows at once. `rts index` rebuilds it in its
background run; a `touchpoints` call that finds it behind rebuilds it
itself. Its tables are created on first use without bumping the graph's
schema version, so an older `rts` sharing the same `graph.db` keeps working.

**Keeping hubs out.** A class named from 150 or more files (34 classes in
steroidd: Slacker in 1,011 files, ContentElement 934, Project 931,
ApplicationService 812, User 508, ApplicationRecord 343) is ignored, and so
is a file held by 8 or more maps, as in related maps. Each remaining
reference from file f to class c counts 1/sqrt(in(c) × out(f)), where in(c)
is how many files name c and out(f) how many classes f names, so a registry
naming forty classes says less than a service naming two; a test file's
reference counts half; and a file several maps hold splits its weight
between them. A map link must weigh 0.1 or more (the median link weighs
0.05, a quarter weigh 0.14 or more; samples on either side put the useful
ones above it), and a map already listed under "Related maps" is not
repeated.

**Budget.** At most 3 map lines and 2 lines for unmapped code, each line at
most 150 characters (two class names a side, one when two would run long),
and the whole section at most 700 characters, enforced. An opened map was
2.4k to 8.3k characters in the event log (median 5.3k).

**Logging.** A `touchpoints` event now also carries `code_links_shown` (the
maps named in the section), `followed_code_link` (set when this call opened
a map an earlier call in the session named there, counted like
`followed_related` but separately), `code_files_scanned` (files read to
rebuild the cache for this call; 0 when it was current) and `elapsed_ms`.
To count them:

```
jq -s '[.[] | select(.tool == "touchpoints")] | {maps_with_code_links: map(select(.code_links_shown)) | length, code_links_shown: (map(.code_links_shown // [] | length) | add // 0), followed: map(select(.followed_code_link)) | length, cold_calls: map(select(.code_files_scanned)) | length}' ~/.rts/events.jsonl
```

### Measured on a copy of steroidd's .rts

- **Cache:** 11,197 files read; 9,682 name at least one project class;
  37,592 (file, class) rows over 4,305 classes. A full rebuild took 0.41 to
  0.44 s in three runs (0.56 to 0.65 s on a busier machine).
- **Latency:** a warm `touchpoints` on a map went from 1.5 ms to 6.9 ms at
  the median and from 1.9 ms to 11.5 ms at p90, over all 163 maps. A cold
  one (cache behind the index) adds the rebuild above, once per reindex,
  and only if `rts index` did not do it first.
- **Coverage:** every one of the 163 maps gains the section. 155 name at
  least one other map; 28 of the 33 maps that list no related maps now name
  at least one. 439 map lines over 378 distinct pairs of maps, against the
  3 edges sessions had written across maps. Before the related-maps
  de-duplication and the line caps, 2,226 map links weigh 0.1 or more.
- **Agreement:** of the 302 related-map listings (maps that share members),
  219, or 72%, are also code-linked at weight 0.1 or more. The code mostly
  confirms what sessions recorded, and adds links they never wrote.
- **Size:** answers for opened maps went from a mean of 4,319 to 4,838
  characters (+12%), median 4,244 to 4,781. Samples: world map engine
  3,819 to 4,009; html board templates 4,682 to 5,295; board print font
  5,031 to 5,610; board change log 4,960 to 5,501; infrastructure footprint
  map board 8,168 to 8,671.

### Co-change was measured and not built

`git log --no-merges -n 1000 --name-only` on steroidd's `dev` (back to
2026-11-18) takes 0.12 s, so cost was not the obstacle. Skipping 82 commits
that touch over 40 files, 1,712 pairs of maps changed together three or
more times. 679 of those are code-linked and 91 share members; 1,016 are
neither. The strongest of those 1,016 all pair "html board templates" or
"board editor print-size parity" with whatever else was being built that
month: co-change here measures where work happened, not what depends on
what, and would need its own hub handling before it could be shown. Static
references answered the question asked; co-change stays a possible later
signal for files that hold no Ruby (prompts, stylesheets, JavaScript).

### Limits

- Ruby and ERB only. JavaScript and TypeScript imports, YAML prompts,
  stylesheets and assets link to nothing, though maps hold them. ERB views
  no map names are not scanned, so a view that calls a map's class shows as
  a caller only if some map holds it.
- The scanner is not a parser. Metaprogramming (`constantize`, `send`,
  classes named in strings other than `class_name:`) is invisible; a
  constant inside a heredoc counts if it names a real class.
- Other files' references are as fresh as the last index; only the opened
  map's own files are read live. A worktree session sees the main
  checkout's references for every file but its map's own.
- Directory members own the files below them, but their files are not
  scanned as the map's own.
- The weights, the 0.1 floor and the 150-file hub line were tuned by reading
  samples from one codebase, not against sessions. Whether sessions follow
  these links is what `followed_code_link` is for; nothing is known yet.
- `rts index` gained a step (`main.go`, `pruneGraph`) that reloads the
  symbols it just wrote, about 0.1 s, to stamp the cache with what the MCP
  server will load.

## Bash reads that slipped past the hook

This section replaces the description in *The Bash hook is a heuristic and can
be bypassed* above. That description is about the old hook.

The old hook checked only the first word of each `|`, `;`, `&&` or `||`
segment. If that word was `cat`, `head`, `tail`, `sed`, `awk`, `nl`, `less`,
`more`, `bat` or `view`, and any other word in the segment resolved under the
session's cwd, it denied the command. It never looked at `grep`, `rg` or
`git grep`. It ignored newlines and `$(...)`, and it resolved every relative
word against the session's cwd, even after a `cd` somewhere else.

### What the transcripts show

The corpus is every Bash `tool_use` in the 29 steroidd transcripts under
`~/.claude/projects/` (main checkout, six worktrees and their subagents),
dated 2026-11-07 to 2026-12-24: 3,724 commands, 2,528 of them between
2026-11-15 and 2026-12-15. The tool result after each call shows whether the
hook denied it. The old hook's code, replayed over the corpus, agrees with
those results on 3,722 of the 3,724 commands.

A "code read" here is a command that prints project source: a read, or a
search that prints matching lines, of a file in the checkout, the main
checkout or a sibling worktree. Logs, `tmp/`, `vendor/`, `node_modules/`,
`docs/`, dot directories, Markdown and text files do not count. Neither does
anything that prints only a count, a file list or history. The corpus has
523 code reads, 344 of them in the month window. The old hook denied 36 of
the 523 (19 in the window), so 487 got through (325 in the window). That
fits the estimate of about 360 bypasses.

The bypasses were almost all searches and script reads, which the old hook
never examined, not the `cat` and `sed -n` it was written for. The table
counts the commands that print code by what printed it. A command with two
shapes is counted under both.

| Shape | Only inspection | Also edits or runs something |
|---|---|---|
| `grep` (including `command grep`, `/usr/bin/grep`) | 146 | 56 |
| `rg` | 89 | 22 |
| `git grep` on the working tree | 43 | 31 |
| `rtk proxy git grep` | 18 | 5 |
| `python3 -c "...open('app/...')..."` | 51 | 3 |
| `python3 - <<EOF` reading a source file | 46 | 10 |
| `rtk proxy grep` / `rtk grep` | 8 | 1 |
| `ruby -e 'File.read(...)'` | 4 | 0 |
| `rtk proxy sed -n`, `rtk proxy cat` | 2 | 1 |

These shapes overlap with the ones above. Of the 365 inspection-only
commands, 299 are pipelines and 274 are compound (`;`, `&&` or several
lines). 58 use a glob or brace path, 29 loop with `for f in ...; do ...
"$f"`, and 15 start with `cd dir &&`. Four use command substitution, two use
a here-string, and one uses an absolute path into a worktree.

The old hook also made many false denials. It denied 229 commands on replay,
and only 36 of them printed code. The other 193 were false positives:

- 52 `cd`'d into another repo first, such as `~/Development/virtual-me`.
- 41 read logs or `tmp/`.
- 29 were `cat > file <<EOF` writes.
- 23 had an option value taken for a path. `tail -n 60` counted as a read of a
  file named `60`, and `head -c 6000` as a read of `6000`.
- 48 more were other non-code reads: home dotfiles, `~/.virtual-me`,
  `git show rev:path | sed -n`, and `sed -n 1,5p` applied to an `ls` listing.

### What the hook does now

`hook/shell.go` now parses the command line. It handles quotes, escapes,
pipes, lists, newlines, redirections, heredocs, here-strings, and command and
process substitution. `hook/bashread.go` then classifies each simple command:

- It follows `cd`, `git -C`, variable assignments, `export` and `for` loop
  variables.
- It strips wrappers: `command`, `env`, `timeout`, `rtk`, `rtk proxy`,
  `xargs`, a leading backslash and absolute binary paths.
- It parses the options of each reader and search tool, so the pattern and
  option values are not taken for paths.

A command line is denied only when every part of it is inspection and at
least one part prints project code. Inspection means reads, searches,
listings, echoes, read-only git, and scripts that neither write nor spawn
anything. A search is denied with a short pointer to `search_text`,
`find_symbol` and `view_file` with offset and limit. A read gets the existing
`view_file` message.

On the corpus, the new hook denies 389 of the 523 code reads (74%, against 7%
before). That covers 365 of the 487 bypasses (75%) and 24 of the old hook's
36 catches. In the month window it denies 274 of 344 (80%), which covers 262
of the 325 bypasses. Every one of the 389 denials prints project code. None of
the old hook's 193 false positives is denied any more.

### What is deliberately allowed

- **A code read in a command that also edits, writes or runs something.**
  This covers 122 commands, for example `sed -i ... && grep -n ... file`, a
  Python script that reads and writes a file, `bin/rails test ...; grep ...`,
  a `> file` redirect and `rubocop`. Denying the read would also deny the edit
  or the test run. This also stops denying 12 commands that the old hook
  caught.
- **Listings.** 92 `ls`/`find` listings and 54 `grep -l`/`rg -l`/`-c`
  commands, which print only file names or counts. `find -exec cat` and
  `| xargs grep` after a listing of code are still denied. Whether plain
  listings should point to `list_directory` is still open.
- **History.** 44 `git show rev:path` and 29 `git grep` on a revision.
  `git diff`, `git log -p` and `git blame` are also allowed. RTS cannot read a
  past revision.
- **Non-code and other places.** Logs, `tmp/`, scratchpads, `vendor/`,
  `node_modules/`, `docs/`, dot directories, `.md`/`.txt`/`.log` files, other
  repos, and paths the hook cannot resolve, such as an unknown variable or a
  `cd` to an unknown place.
- **Commands it does not recognize, and script files.** Rails runner, bundle,
  `python3 script.py` and the like. Their reads are invisible to the hook.

### False-positive review

I reviewed the new denials in four rounds and fixed each cause I found.

1. A first pass over 85 new denials found six false positives. All were
   Python scripts with a regex or bare file name in a string literal that
   was taken for a path. A literal now counts as a path only if it has a
   directory part and its first directory exists.
2. A random sample of 40 had one false positive. A `for` variable was
   expanded inside a `python3 -c` body, which split the body into extra
   arguments.
3. A second sample of 40 had one false positive. A `~/...` literal pointing
   to another repo was resolved as if it were inside the project.
4. A third sample of 40 had no false positives. The closest call was a Python
   dry run of string replacements that prints a code excerpt and writes
   nothing. That is a read.

### What is not verified

- The replay calls the decision function. It does not run the installed
  binary under Claude Code.
- The rtk hook may rewrite a command before or alongside this one. The
  transcripts show commands as Claude wrote them, and that is what the replay
  uses.
- Bare names and `git grep` paths are checked against the files on disk
  today. Two worktrees in the corpus are gone, so a few of their commands
  replay as allowed.
- Reads through `bin/rails runner`, through script files, and through
  `while read f` loops remain invisible to the hook.

## Why find_symbol still missed, and what is left

The event log holds 1,000 `find_symbol` calls made in steroidd (main checkout
and its worktrees) since 2026-09-09. Before 2026-12-15 14:00 (+07:00), when PR
#15/#16 went in, 80 of 938 missed: 8.5%, falling month by month (September
10.4%, October 12.7%, November 8.1%, December 4.4%). From then to 2026-12-24,
1 of 62 missed (1.6%, 26 sessions): `Schematist`, a gem's class.

Each of the 66 distinct missed names was checked against steroidd's history:
whether `dev` defined it when it was asked for, whether a branch did, and
whether the current code does.

| Cause | Names | Misses |
|---|---:|---:|
| **Fixed now** | | |
| A gem's class (Schematist, Positioning, RubyUI::HoverCard) | 3 | 12 |
| An association (`has_many :included_report_chapters`) | 4 | 4 |
| A `Data.define` constant (`Value`, `Dataset`, `Pdf::RenderedHtml`) | 3 | 3 |
| A name used only as a namespace (`class Pdf::PriorityCard::Component`) | 2 | 2 |
| `attr_accessor :lookup_only` | 1 | 1 |
| Owner and member (`ReportChapter#to_markdown`) | 1 | 1 |
| A Stimulus controller (`AutogrowController`) | 1 | 1 |
| A column from db/schema.rb (`html_slide`) | 1 | 1 |
| **Already answered by today's index (timing)** | | |
| On a branch then, merged since | 15 | 18 |
| On `dev` then, but not yet in the index | 8 | 8 |
| Not indexed then (an alias, a `Data.define`, a column), defined plainly since | 3 | 5 |
| **Still missing: nothing by that name exists** | | |
| Removed or renamed since (`HtmlGenerator`, `BoardParts::ConversionPass`) | 8 | 9 |
| A wrong form of a real name (`VisualizationVersion::Recorder`, `Proofread`) | 9 | 9 |
| A route helper (`project_phase_workshop`) | 1 | 1 |
| A guess with nothing near it (`ProjectAlias`, `LikeC4`) | 6 | 6 |

The timing rows are the misses the refresh, the reindex on a stale miss and
the worktree fallback already deal with. Ruby-side parser gaps, gems and the
query's shape caused the rest that could be fixed.

### What changed

- **The Ruby parser lost its place in 14% of files.** An endless method
  (`def label = "x"`), a one-line `class Error < StandardError; end`,
  `private def`, `class << self`, `x = if ...`, and an `end` or `if` inside a
  heredoc each moved the nesting count without the matching move, and every
  symbol after it was filed under the wrong class. 1,564 of steroidd's 10,899
  Ruby files ended the parse unbalanced; now 10 do (a `%w[...]` word list
  spanning lines, a heredoc opened inside a string). Containers are also full
  names now (`Projects::Reports`, not `Reports`), and defs in `class << self`
  and `class_methods do` are class methods.
- **The index records what Rails and metaprogramming define**: associations,
  `attr_*` and `attribute`, `delegate` (with its prefix), `alias_method` and
  `alias`, `define_method(:literal)`, CamelCase constants (`Data.define`,
  `Struct.new` and `Class.new` as classes, whose `do` block is their body, and
  `Foo = Other::Class` as an alias), db/schema.rb columns under their table,
  and a Stimulus `export default class extends Controller` under the name its
  file gives it.
- **The query reads more shapes**: `Owner#member` and `Owner.member` (also a
  member defined in a concern namespaced under the owner), a name that only
  ever appears as a namespace (answered with up to 10 classes inside it), and
  letter case (`HTMLGenerator`) between names of the same sort only, so
  `Proofread` is not answered with a method `proofread`. Stand-ins never hide
  a real definition: a column answers only when nothing else has the name, and
  a constant alias or a Stimulus controller follows the classes the looser
  tiers find (`ProofreadsController` gives the Rails controller, then the
  Stimulus one).
- **A gem's class is looked up in the gem.** On a miss whose first segment
  names a gem in Gemfile.lock (`Schematist` is schematist, `RubyUI` is
  ruby_ui), the installed gem is found in vendor/bundle, the version managers'
  Ruby installs (the project's .ruby-version first) or the system gem
  directories, its lib/ and app/ are parsed once per process, and the answer
  gives absolute paths under "from the gem schematist 1.1.0". A locked gem
  that is not installed is named in the miss. Logged with `"source":"gem"`.
- **A miss names the nearest definitions with their lines**, at most 5, in
  place of a bare list of names: the same name under another namespace first
  (ranked by how much of the namespace it shares: `VisualizationSource::Recorder`
  for `VisualizationVersion::Recorder`), then a longer or shorter form
  (`Proofreader` for `Proofread`), then a typo, ignoring case, underscores and
  a trailing `?`/`!`. With nothing near, it says so and names search_text.
  Miss answers average 504 chars against 265 before; the old list cost a
  second lookup to get a path.
- **Events carry `match`**, the tier a hit came from, so the log can now show
  which of these looser tiers earn their keep.
- **An old index is rebuilt.** `IndexVersion` (now 2) is stamped into
  fingerprints.json; one without it reads as `ErrIndexOutdated`, which the
  SessionStart hook already treats like missing fingerprints (it spawns
  `rts index`), and a find_symbol miss now reindexes on it as on drift.

### Replay

Every historically missed name, looked up against an index of today's
steroidd built into a temp directory: the old code finds 26 of the 66, the
new 42 (16 more, 3 of them in gems). The 24 left name nothing defined in the
current code. For 5 of the 9 wrong forms the miss answer's first line is the
name that exists (`VisualizationSource::Recorder`, `Proofreader`,
`mark_proofread`, `Mcp::TimelineEvents`, `CustomReportPage::ValueCreation`);
for the others it is lower in the five, or the intent is unclear. Weighted by misses: of the 81 misses since 2026-09-09, 25 would
still miss today, all of them names that do not exist.

The 698 distinct names ever looked up were replayed too: the old code finds
636, the new 649, and no name it found is lost. 35 answers changed, nearly all
by a row or two more (an attribute or delegate of the same name); one lost a
false row, a class inside a test's heredoc.

### Size and speed

On steroidd: 92,909 symbols become 100,386 (+8.0%; 3,413 columns, 1,447
associations, 1,020 aliases, 720 attributes, 382 delegates, some 1,200 more
classes); symbols.json grows from 18.04 to 19.63 MB (+8.8%) and loads in
about 110 ms. A warm build takes 0.70 to 0.74 s against 0.78 s before: lines
are dispatched on their first word before any pattern runs, and scripts are
no longer parsed as Ruby first. A miss now costs about 30 ms for the looser
tiers and the nearest names, plus 30 to 110 ms the first time a gem is parsed.

### Limits

- Names the index cannot see remain misses: route helpers, enum methods,
  `define_method` with an interpolated name, `delegate_missing_to`, a
  `Data.define` written with braces.
- The gem lookup matches the gem's name to the constant's first segment; a
  gem whose namespace differs (actionpack's ActionController) is not found,
  nor a git-sourced gem under bundler/gems.
- The brief's message for a rebuild still says the index has no
  fingerprints when it was in fact built by an older rts; the rebuild itself
  is right.
- The mcp tests that do not set HOME (graph_test.go among them) write their
  events into the real ~/.rts/events.jsonl: some 1,800 events sit there under
  temporary-directory roots, this work's own test runs included. They do not
  skew per-project numbers, but they inflate the log.

## Does a mapped area orient faster? Logging edits, and keeping tests out of the log

The question: do sessions that get a map from `touchpoints` reach their first
edit sooner? A previous analysis could not answer it. `~/.rts/events.jsonl`
recorded RTS calls and no edits, and the transcripts that do hold the edits
are deleted with the worker. The RTS server numbers its sessions itself
(`session-20261224-...`), so even with edits in hand they could not be matched
to a Claude Code session. Both are fixed below, from the day the new binary
and hook matcher are installed; nothing earlier can be recovered.

### What is logged now

**An `edit` event for every Edit, Write, MultiEdit and NotebookEdit call**,
written by the PostToolUse hook that already runs `rts hook`:

```
{"time":"2026-12-24T14:58:21Z","session":"claude-e2e","root":"/path/to/project","tool":"edit","path":"app/x.rb","response_chars":0,"first_edit":true,"rts_session":"session-20261224-145821-b0e6","join":"pid"}
{"time":"2026-12-24T14:58:21Z","session":"claude-e2e","root":"/path/to/project","tool":"edit","path":"app/y.rb","response_chars":0,"rts_session":"session-20261224-145821-b0e6","join":"pid"}
```

`session` is the Claude Code session id from the hook input (a UUID in real
use), not an RTS one. `path` is relative to the checkout, so a worktree's
edits read like the main checkout's; `root` is the same resolved project root
the MCP events carry. `first_edit` is present (and true) on a session's first
edit in a project, absent otherwise. `agent` carries the hook input's
`agent_id` when Claude Code sends one for a subagent's call. Edits outside
the checkout, under `tmp/`, `.claude/`, `.rts/`, `.git/` or `node_modules/`
(which covers scratchpads, as those live outside the project), and edits to
protected files such as `.env` are not logged.

The hook reads no index and no map. Its cost is a few stats, one small
marker file per session and project (`~/.rts/edits/<session>-<root hash>`,
created with O_EXCL so two simultaneous edits cannot both be first, and
pruned after 14 days), and a read of `~/.rts/live`. Ten edits in a row ran at
about 24 ms each, process start included.

**The touchpoints event has a new field, `answer`**: `hit` (a map was
opened), `suggest` ("No feature is named ... Mapped features that match it"),
`miss` ("Nothing mapped matches"), `class` (a class or file name, answered
with the maps it belongs to and its connections: not one of the three above,
and not in the question) and `unmapped` (the project has no maps). Existing
fields are untouched. Events from before this change have no `answer`.

### How an edit is tied to RTS calls

Claude Code starts one stdio server process per session, and passes it
nothing that names the session that I could find: the config's `env` block is
fixed text, and the server runs with `env: {}` (see the `RTS_DISABLE` note
above), so the shell's `CLAUDE_CODE_SESSION_ID` does not reach it. Claude
Code's debug log of the connection shows no session id being sent, though it
does not show the wire. So the join goes by process:

1. At start the server writes `~/.rts/live/<pid>.json` with its own pid, its
   **parent's** pid (Claude Code: the debug log shows Claude sending SIGINT to
   the server process, so it is a direct child), its RTS session id and root. It
   removes the file on a clean exit. A file left by a killed process is
   removed by the next reader after a `kill -0` shows the pid is gone.
2. On an edit, the hook walks up its own process tree (its parent first, then
   `ps -o ppid=` a hop at a time, at most eight hops) and takes the first
   ancestor that is some live server's parent. That is the Claude Code process
   that started both. The edit event gets that server's session as
   `rts_session` and `join: "pid"`.
3. If the server was handed the Claude session id (`CLAUDE_CODE_SESSION_ID` in
   its environment, which the Bash tool sees but a server probably does not),
   that match comes first, as `join: "env"`. This is kept for the day it works;
   I could not inspect a running server's environment to check.
4. The result is kept in the session's marker and reused while that server
   still runs. A session whose server was not up yet at its first edit is
   joined at a later one; the recipe reads the first `rts_session` any edit
   of the session carries. A resumed session gets a new server, and its later
   edits join to that one; the recipe still follows only the first server.

**Subagents** share the parent's server process, and their hooks carry the
parent's session id, so their edits join to the same RTS session as the
parent's. The first edit is the session's first, whoever made it: a subagent
that edits before the main agent does makes `first_edit` true on its edit.
Where Claude Code supplies `agent_id` the event has `agent`, so a recipe can
restrict itself to main-thread edits. A Claude Code started inside another's
Bash tool has the outer one among its hook's ancestors too, but its own server
is nearer, so it joins to its own.

There is no join by project and time window: with two sessions open in one
project it would give one the other's calls, and the sessions with no server
(RTS off) are the control group that would be spoiled. An edit that cannot be
joined has no `rts_session` and the recipe counts it as `unjoined`.

### The recipe

Per Claude session, from the first `touchpoints` call to the first edit,
grouped by the answer class of that first touchpoints call. Scratch-directory
events (below) are skipped. A session whose server never called touchpoints
before its first edit is `no touchpoints`, the comparison group;
`seconds_from_first_rts_call` is its yardstick against the others (the
server only logs when it is called, so it starts at the first RTS call, not
at session start). Times are whole seconds.

Save as `orient.jq` and run `jq -s -f orient.jq ~/.rts/events.jsonl`; the
per-session rows are `.sessions`, the summary `.by_class`.

```jq
def scratch: (.root // "") | test("^(/private)?/(var/folders|tmp)(/|$)");
def ts: (.time // "1970-01-01T00:00:00Z") | fromdateiso8601;
def median: sort | if length == 0 then null else .[(length - 1) / 2 | floor] end;

[ .[] | select(scratch | not) ] as $log
| ($log | map(select(.tool != "edit" and (.session // "") != "")) | group_by(.session) | map({key: .[0].session, value: sort_by(ts)}) | from_entries) as $rts
| [ $log[] | select(.tool == "edit") ] | group_by(.session)
| map(
    . as $edits
    | ($edits | map(select(.first_edit == true)) | first) as $first
    | select($first != null)
    | ($edits | map(select((.rts_session // "") != "") | .rts_session) | first) as $rs
    | ($first | ts) as $t_edit
    | ($rts[$rs // ""] // []) as $calls
    | ($calls | map(select(.tool == "touchpoints" and ts <= $t_edit)) | first) as $tp
    | { claude_session: $first.session,
        root: $first.root,
        join: ($edits | map(.join // empty) | first),
        class: (if $rs == null then "unjoined"
                elif $tp == null then "no touchpoints"
                else ($tp.answer // "unclassified") end),
        seconds_to_first_edit: (if $tp then $t_edit - ($tp | ts) else null end),
        rts_calls_to_first_edit: (if $tp then ($calls | map(select(ts >= ($tp | ts) and ts <= $t_edit)) | length) else null end),
        seconds_from_first_rts_call: (if ($calls | length) > 0 and ($calls[0] | ts) <= $t_edit then $t_edit - ($calls[0] | ts) else null end) }
  ) as $sessions
| { sessions: $sessions,
    by_class: ($sessions | group_by(.class) | map({
        class: .[0].class, sessions: length,
        median_seconds: (map(.seconds_to_first_edit | numbers) | median),
        median_rts_calls: (map(.rts_calls_to_first_edit | numbers) | median),
        median_seconds_from_first_rts_call: (map(.seconds_from_first_rts_call | numbers) | median) })) }
```

On a hand-made sample (hit, miss, suggest, no touchpoints, unjoined, and a
scratch event) it returns one row per class, for example `hit`: 1 session,
60 s, 2 RTS calls; `suggest`: 120 s, 2 calls. On the real log it returns
`{"sessions":[],"by_class":[]}`, as no edit event exists there yet. The
sample is what checks the arithmetic; it is not data.

### Tests no longer write into the real log

Every package whose tests log (mcp, hook) now runs under `logsafe.Main`
(`internal/logsafe`): HOME is a throwaway directory for the whole run, and
the run fails if the real `~/.rts/events.jsonl` gained an event whose root is
a temporary directory while it ran. It looks for scratch roots, not growth,
because real sessions append to the same file during a run. A test in each
package (`TestTestsDoNotTouchRealEventLog`) calls the logging code with no
HOME of its own and fails if the log path resolves to the real one or
scratch events appeared there. The log path is `mcp.LogPath()`, so every
writer and reader goes through one place.

The real log was not touched. It holds 1,883 events rooted under
`/var/folders`. The readers that matter now ignore them: `get_stats` skips any
event whose root is under `/var/folders`, `/private/var/folders`, `/tmp`,
`/private/tmp` or the OS temp directory, and so does the recipe above.
`index.rankHot` already matches on the exact project root, so a scratch event
cannot rank a real project's files (it was left as it is: tests in `index/`
build projects in temp directories and read a log from them). `rts doctor`
still counts every line in the file.

### Limits and what is not verified

- The join was run end to end with the built binary: an `rts mcp` and an `rts
  hook` started from one shell, the hook once directly and once through a `sh -c`
  wrapper (which uses the `ps` walk). It was not run under Claude Code itself.
  It relies on Claude Code being the server's parent and an ancestor of every hook.
- Whether the hook input carries `agent_id` for subagents, and whether a
  resumed session keeps its session id, are assumed from Claude Code's
  behaviour, not seen.
- Edits made by other means (`sed -i`, a Python script, `rails generate`) are not
  seen: the hook only watches the four tools. A session that edits only that way
  has no first edit here.
- The hook has to be wired for edits: add `|Edit|Write|MultiEdit|NotebookEdit` to
  the PostToolUse matcher that runs `rts hook` in the project's
  `.claude/settings.local.json`, and `make install` the new binary. Neither was
  done here.
- A session with `RTS_LOG=0` or `RTS_DISABLE=1` logs nothing.

## Maps filed by category

`touchpoints` found a map by its words (`graph.Search`: each query word must
begin a word in a map's name, summary, files or notes). A session rarely words
a task the way the map's author worded the map, so the right map was often
there and not found. In a blind test on 116 real queries against steroidd's
maps, word search put the right map in its top three 48% of the time.
Choosing by meaning from a category tree, then from that category's short
list of maps, put it there 76% of the time.

### What was built

- **A fixed, closed tree per project.** Top-level categories, some with one
  level of subcategories, each with a one-line scope note. It is written
  whole by `rts categories import <file.json>` from a file a person reviewed,
  never piecemeal by a session. Import checks everything first (every
  assignment names a stored map, every category exists, a category with
  subcategories is filed into one of them, at most two also-listings, no map
  left out, no map named like a category) and writes nothing unless all of it
  is valid; `--dry-run` stops after the check. `rts categories export` prints
  the tree and filings back in the same shape.
- **Storage** is two tables in graph.db (`categories`, `feature_categories`),
  created on open when missing. The schema version is left at 5, as with the
  code reference cache, so an older rts sharing the graph keeps working; the
  maps it saves show as "Not filed yet".
- **The brief** shows the tree in place of the list of maps: every category
  and subcategory with its count and scope note, and one line on how to use
  it. Its maps' files are no longer hashed at session start. The tree is
  most of the 8,000-character budget, so findings give way first, down to
  titles only, and scope notes are cut only once no finding fits. With
  steroidd's proposed tree (14 categories, 7 subcategories, 163 maps, about
  5,300 characters of names and notes) and its 60 findings, the brief is
  7,958 characters: the whole tree plus six finding titles, where it had six
  findings in full before. A project without categories gets the brief it
  had.
- **`touchpoints`** resolves a name in this order: exact map name, exact
  category or subcategory name ("Category / Subcategory", or the subcategory
  alone when only one category has it), class or path, word search. A
  top-level category with subcategories answers with them and the names of
  their maps; any other category answers with its maps and a 140-character
  summary each, also-listings marked. A search that finds nothing, or only
  maps holding the words in their files or notes, ends with the category
  names. A map opened by name says where it is filed. Maps without a
  category are listed under "Not filed yet", so none is out of reach.
- **`record_feature`** takes `category` (required for a new map in a
  categorized project, kept on update when left out) and `also` (at most
  two); an unknown category is refused with the valid ones. `project_map`
  lists each category's maps.

### How to measure it

Every touchpoints call that answers with a category logs `answer:"category"`,
`category` (what was browsed) and `matches` (how many maps it listed). When
the session then opens one of those maps, that call logs `followed_category`.
Once steroidd's tree is imported, compare per session over a few weeks:

- the share of touchpoints calls that browse a category, against `suggest`
  and `miss` answers before and after;
- how often a category answer is followed by opening a map it listed (the
  category led somewhere), and how often by a second category or a word
  search (the first pick was wrong);
- whether sessions that browse go on to explore less: fewer Explore agents
  and reads between the touchpoints call and the first edit.

## Ranked word search, and maps that learn other names

Three faults in `graph.Search`, seen on real queries: every query word had to
match, so one stray word ("security one-pager maturity wheel" against the map
"security one-pager wheel scores") found nothing; word forms matched one way
only ("draft" found "drafting", "drafting" missed "draft"); and every word
weighed the same, so "report" or "board", in dozens of maps, counted like
"assignee".

### What changed

- **Weighted words.** Each word weighs `ln(1 + maps / maps holding it)`,
  times where it is found: name or other name 5, summary 3, member names and
  paths 2, notes 1, as before.
- **Word forms both ways,** through a small suffix stemmer (a plural, then
  one of -ing, -ed, -tion after a t, -ization, or a final e, Porter's rule for
  when an e stays). The prefix match stays for cut-off words ("temp" finds
  "template"). Every merge was checked against the words of steroidd's 163
  maps, and the rules were narrowed until no two plain words merged: "bare"
  stays apart from "bar", "state" from "stat", "theme" from "them",
  "setting" from "set", "station" from "stat"; four -tion words and "paste"
  that would merge with another word ("production" with "product") are
  listed and never cut. Inflections that are also nouns still merge
  ("meeting" with "meet", "findings" with "find").
- **Partial hits.** Maps holding every word come first, as before. Maps that
  lack some follow, under their own heading, each saying which words it
  lacks. A partial hit must hold half the words; the rarest of them and half
  the weight, or 70% of the weight without it; words found on average in
  member names or better; at least one word that one map or at most 15% of
  maps hold; and score 60% of the best hit. A word no map holds is left out
  of the weights (it would otherwise sink every map) and listed as missing.
  Ties go to the map with the shorter name. The answer format, the 8-hit cap
  and the category names after a weak answer are kept; a partial best hit
  now counts as weak.
- **Other names.** `record_feature` takes `aliases` (added to what the map
  has) and `remove_aliases`; sent with only `feature`, they change the other
  names and leave the map alone, so adding one costs no resend. They live in
  a `feature_aliases` table created on open (schema version still 5). An
  other name is unique, and is no map's name and no category's, case
  ignored (Unicode too, compared in Go rather than by SQLite's ASCII-only
  NOCASE), and does not name code: a path, a class the index knows, or a
  map's member or connection, which touchpoints must keep answering with the
  maps it belongs to. A new map may not take another map's other name.
  Sent with only `feature`, other names refuse any other map field rather
  than drop it. An exact other
  name opens the map ("Matched other name …"), word search counts it as the
  name, an opened map lists them, `project_map` shows them, and `rts
  categories export`/`import` carry them per assignment (an assignment
  without the key keeps the map's, `[]` clears them).
- **Learning from misses.** A session's `touchpoints` queries that found no
  map or only weak or partial hits are kept in memory for the session. When
  it saves a map, the reply lists the ones that do not now name something
  exactly or name code, and says how to add those that mean this map as
  other names. The queries it looked at are then forgotten, so a later save
  lists only what was missed since. Nothing is added by itself.
- **Logging.** A touchpoints `hit` opened by an other name carries
  `alias_of` (the map); a `suggest` whose best hit is partial carries
  `partial: true`; `record_feature` carries `aliases_added`, only the names
  new to the map.

### Measured offline

From `~/.rts/events.jsonl`: steroidd touchpoints queries that were not a map
name, category or class, paired with the map the same session opened by name
or saved within its next three touchpoints/record_feature events, kept when
query and map name share a word stem of four letters or more: 135 pairs.
Both searches ran on steroidd's graph.db, opened read-only.

| | old Search | new Search |
|---|---|---|
| paired map in top 3 | 103 (76%) | 106 (79%) |
| paired map first | 83 (61%) | 89 (66%) |
| paired queries with no hit | 6 | 2 |
| all 285 distinct non-exact queries with no hit | 31 | 12 |

19 queries went from no hit to some hit, 17 of them with partial hits only.
Of the first 20 partial hits listed, 13 were the map meant or a plausible
one and 7 were junk (e.g. "mcp oauth token" listing an MCP table map for the
word "mcp"); before the 60% rule, 13 of 20 were junk. The top-3
number moves little because these pairs already share a word with the map's
name by construction, which is the case word search was good at; PR #20's
blind test (48% top-3) measured the case it was not, and categories remain
the answer there. Gains in top-1 came mostly from the shorter-name tie-break.
A search over steroidd's 163 maps takes about 13 ms, against 6 ms before.

## Removing, renaming and restoring maps

A map's name is its key, and until now nothing could rename or delete one: a
map went only when `rts index` pruned it for having no members. A cleanup of
real maps (retire maps for deleted code, merge duplicates, fix misleading
names) needs all three, and needs each to be undoable.

### What was built

- **`rts graph rm [--dry-run] NAME...`** saves each map to `feature_history`
  as a removal, then deletes it with its members, connections, notes,
  category filings, other names, the nudges that name it, and the `refs`
  rows no other map uses. Every name must be a map's own name (an other name
  is refused with the map it belongs to), or nothing is removed; all names go
  in one transaction.
- **`rts graph rename [--dry-run] [--keep-old-name] OLD NEW`** changes
  `features.name`. What is keyed by the map's id (members, connections,
  notes, filings, other names) stays with it; `feature_history` rows, nudges
  and `.rts/voices.json` (the move `record_voices`' `renamed_from` makes) are
  carried. NEW passes the checks a new map's name does, case ignored: not
  another map's name or other name, not a category's name or path. If NEW is
  one of the map's own other names it becomes the name and stops being an
  other name, so renaming back after `--keep-old-name` is exact.
  `--keep-old-name` adds OLD as an other name under the usual alias rules (a
  refusal there refuses the rename).
- **`rts graph restore [--dry-run] NAME [--version N]`** brings back a
  removed map, or an earlier version of one that exists (whose current
  version is saved first, so the restore undoes). N is a `feature_history`
  id; the dry run lists the choices. A removed map's name must be free. An
  other name another map has taken since, or a category that is gone, is
  left out and printed as a warning rather than blocking the undo.
- **Snapshots hold everything restore needs:** the map, its other names
  (`[]` when it has none), its filing by category path with the import's
  reason and also-listings, and the paths of its code names. `Record` writes
  the same snapshot on every re-save. Older rows lack filing and refs;
  restoring one keeps the map's current filing (or leaves a removed map Not
  filed yet, with a warning).
- **History lives.** A name's rows are read as lives, each ended by the row
  its removal wrote (`removed_by`, kept under the name column
  `\x1fremoved\x1f<name>`; see below). Rows after the last removal are the
  current map's versions. This is what lets restore refuse a removed map
  whose name another map has since taken, keeps a rename from carrying a
  removed namesake's versions, and stops the 3-version trim from ever
  deleting an earlier life (the trim now works within the current life).
  `rts index` now saves each map it prunes as a removal too, so a pruned map
  is restorable. Rows of a map that went before removals were marked are
  closed off when the name is next taken.
- **Dry runs** do the whole change in the transaction and roll it back, so
  they report exactly what would happen.

### Voices, nudges, live servers

- **Voices of a removed map are kept** under its name, as with a pruned map:
  they are colleagues' words, the graph cannot snapshot them, and a map
  restored (or saved) under the name picks them up. `rm` says how many
  remain. A rename moves them; voices.json is written while the graph
  transaction is still open and written back if the commit fails, and an
  unreadable voices.json refuses the rename with nothing changed.
- **Nudges** are deleted with a removed map and carried by a rename; they
  are session-scoped and not restored.
- **Running `rts mcp` servers need no restart:** they open graph.db and
  read voices.json on every call and cache only the symbol index, so a
  change is seen on the next call (tested with one server's caches and
  logger kept across the change). A session that already holds the old name
  in its context finds no map by it unless `--keep-old-name` was used.
- **Older builds and the trim.** Every session started before this build
  was installed runs an `rts mcp` whose re-save trims a name's history with
  `name = ? COLLATE NOCASE`, keeping the newest three rows. Under the plain
  name a removal row would go after one re-save when `rm X` then `rename Y
  X` carried Y's versions after it, or after three re-saves of a new map
  under the removed name. Removal rows are therefore stored under a name
  column that query cannot match (`\x1fremoved\x1f` + name), in the same
  table so every version keeps one number sequence; older builds never read
  history, so nothing breaks for them. The old trim can still drop a removed
  map's earlier, non-removal versions, never the removal itself. And `rm`,
  `rename` and `restore` refuse (a dry run warns) while `~/.rts/live` lists
  a running `rts mcp` for this project that started before the rts binary's
  modification time, naming each one's pid and Claude session to restart;
  `--force` goes ahead.
- **Two maps under one name.** After `rm X` and `rename Y X`, a bare
  `restore X` is refused with both maps' versions listed; `--version` picks.
  `rm` prints its undo with the exact `--version`.
- **Voices left under a new name.** A rename into a name that holds a
  removed map's voices is refused unless `--take-voices`, since merging the
  piles cannot be undone; the dry run says so too, and takes no lock.

### Limits

- `rts graph rm|rename|restore` now shadow printing a map whose name starts
  with those words.
- Restored members are as they were saved; if their code is gone, the next
  `rts index` prunes the map again (saving it again first).
- Not run against a real project: tests use synthetic graph.db fixtures,
  including rm then restore and rename then rename back round trips.
