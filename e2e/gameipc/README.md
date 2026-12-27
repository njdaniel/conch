# Test programs for the game adapter

The game adapter is a small Windows program that exchanges messages with a game over shared memory. These programs let it be tested without the game. They are for tests only: no release archive, installer or image contains them, and nothing here changes anything for users.

This is part 1 of 4 (issue #3407): how the fake game attaches to the memory and makes its calls. The messages of a mission come with part 2, the faults and the other server with part 3.

The numbers such as G-304 or H-05 are those of the specification, which isn't in this repository.

| Folder | What it is |
|---|---|
| `fakegame/` | the program that takes the game's place, and the H tests |
| `fakegame/game/` | its steps, commands and records, without Windows, so they are also tested on Linux |
| `fakegame/layout/` | its names, rights, sizes and positions |
| `testserver/` | a plain server for checking the fake game. It has names and positions of its own and shares only `winmem` |
| `winmem/` | the one package that calls Windows and imports `unsafe`. It knows no name, size, position or meaning |

`rules_test.go` holds the rules about who may import what. It runs on Linux too.

## What a pass proves

A pass with these programs proves that the adapter fits the specification. It doesn't prove that the adapter works with the real game: where the specification is wrong about the game, both sides are wrong in the same way.

The tests on Linux run the fake game's steps against a simulation of Windows. They don't replace the H tests. Of those only a run on Windows counts, in the CI job `gameipc-windows`.

## Building and testing

The programs build only for 64-bit Windows:

    GOOS=windows GOARCH=amd64 go build -o somewhere/ ./e2e/gameipc/fakegame ./e2e/gameipc/testserver

On Windows, all tests, and on other systems those that need no Windows:

    go test -p 1 ./e2e/gameipc/...

`-p 1` is needed on Windows: the shared objects have fixed names, so two tests at once would disturb each other. For the same reason no other program that uses these objects may run.

Three variables help where Go isn't installed or the records are wanted:

| Variable | Effect |
|---|---|
| `GAMEIPC_FAKEGAME`, `GAMEIPC_TESTSERVER` | paths of the two programs. If one is missing, the H tests build both |
| `GAMEIPC_RECORDS` | a folder that gets every record of both programs, one file for each test and program |

Tests of waiting run in real time. A case is too slow if the records show that the computer or the test's own steps were late. Then the log says `TOO SLOW` with the reason, and the case is repeated; the third such try fails. The limits stay the same. If the fake game itself waits too long or too short, the case fails at once. To tell the two apart, the tests keep two threads that only sleep for a moment again and again: when the computer stands still, they do too.

An H test that is listed in `ci/quarantine.yml` runs nowhere: the Windows job leaves it out, and the nightly run is on Linux. So repair such a test instead of listing it, or run it by hand on Windows.

## Common to both programs

Both read commands from standard input and write records to standard output, one JSON object in each line (G-905). A line can have any length.

- `t` is the kind of a record, and `at_ns` its time.
- **The shared clock** (G-909): every member that ends in `_ns` is Windows' performance counter in whole nanoseconds, or a length of time. It is the same clock for all programs on one computer. The first record, `hello`, also gives `utc`, taken at the same moment, in steps of 100 ns since 1970. That one is only for orientation.
- Times and heartbeats are whole numbers of up to 64 bits. Don't read them into a floating-point number.

## fakegame

It opens the four shared objects and never creates one. The first try comes at the start, the next ones with each call until the memory is mapped (G-101 to G-107).

| Switch | Effect | Requirement |
|---|---|---|
| `-seed N` | the same seed gives the same messages. Preset: 1 | G-904 |
| `-mixed-order` | the writes of each text come in a new random order, and the heartbeat at any place in the hold. Chance also decides whether the number of the queue slot comes from the check of the count or from a new look at it | G-401, G-402 |

### Commands

| Command | Members | Effect | Requirement |
|---|---|---|---|
| `call` | `text`, or `hex` with two digits for each byte | one call with exactly these bytes | G-301 to G-308, G-401 to G-406, G-501 to G-508, G-905 |
| `bulk` | `questions`; `min_names` and `max_names`, from 1 to 64; `pause_ms`, preset 0 | so many bulk questions. The number of names changes from one to the next, except when both bounds are equal | G-505, G-506, G-904, G-907 |
| `silent` | `for_ms` | no call for so long. In the pause of a `bulk` it makes the pause longer by that much | G-202 |
| `stop_at` | `step`; `for_ms`, or without it until `go_on` | stops the next call that finishes this step, once. Several can wait at the same time | G-908 |
| `go_on` | | ends a stop without a time | G-908, G-910 |
| `close_box` | | closes the message box | G-405, G-504, G-910 |
| `summary` | | counts, longest and middle times since the start | table of commands |

    {"cmd":"stop_at","step":"5.6"}
    {"cmd":"call","text":"KILLED\tIda~"}
    {"cmd":"go_on"}

`go_on` and `close_box` act at once, also in the middle of a call. Everything else is taken in the order of sending, once the running call has ended. During a `bulk` that is between two questions. Only another `bulk` waits for the last question, and whatever follows it waits as well. To do something after a whole `bulk`, wait for its `done`.

A time that a command gives, `for_ms` or `pause_ms`, is at most 24 hours. The fake game keeps it by the shared clock, the one of `at_ns` (G-909): in the records it is never shorter than ordered, only a little longer. Go's own timers can end up to a tick of Windows' clock too soon by that measure, so the program waits for the rest as well.

**When the input closes** (G-910), the running call still comes to its end: an open box is closed, and a stop without a time is over. A stop with a time runs out first. **Commands that still wait are left out,** and the record `end` gives their number in `skipped`. That includes the rest of a `bulk`, which isn't counted. So keep the input open until the last answer has come: `fakegame < file` ends before it has done much. If nobody reads the last records, the program waits for 5 seconds and then ends without them.

**Until part 2,** a queued text that begins with `M` is refused before its first step (record `refused`), and the program ends without signing off.

### Steps

`stop_at` and the records name a step by section and number. A step keeps its name wherever `-mixed-order` puts it. The game stops behind the step, with everything that it has then, the lock included.

| Steps | What |
|---|---|
| `4.1` to `4.6` | one call: attached, first lock, heartbeat, look at the server, lock given back, kind decided |
| `5.1` to `5.8` | a queued message: second lock, heartbeat, length checked, count checked, count raised, length, text, lock given back |
| `6.1` to `6.8` | a question: second lock, heartbeat, length checked, `6.4a` length, `6.4b` text, `6.4` both, lock given back, first signal, second signal and wait, answer event reset |
| `6.9` | the answer: `6.9a` heartbeat, `6.9b` copied, `6.9c` slot cleared, `6.9` all of it |

A step that didn't succeed isn't reached: after a wait for the lock that ran out there is no `4.2`. An answer that can't be used has no `6.9b` and no `6.9c`. Step `6.7` is one single call to Windows, so a stop inside it isn't possible.

### Records

| `t` | When | Members besides `at_ns` |
|---|---|---|
| `hello` | first | `utc`, `program`, `seed`, `mixed` |
| `attach` | each try to attach | `call` (0 at the start), `attached`, `opened`, and after a failure `object`, `error_number`, `result` |
| `call` | the end of each call | below |
| `dropped` | a text was lost | `call`, `why` as `lost` below |
| `slot_300` | the slot behind the size was written | `call` |
| `refused` | a queued text with `M` | `cmd`, `hex`, `reason` |
| `stopped`, `resumed` | a stop begins or ends | `call`, `step`; `for_ms`; `by`: `time`, `go_on` or `input_closed` |
| `box_open`, `box_closed` | the message box | `call`, `kind`; `by`: `close_box` or `input_closed` |
| `acted` | `go_on` or `close_box` came | `cmd`, `effect`: whether there was something to end |
| `done` | `bulk`, `silent` or `stop_at` is done | `cmd` |
| `bad_command` | a line that isn't a good command | `reason` |
| `summary` | `summary` came | counts of `kinds`, `results`, `lost`, `answered`, `unanswered`, `misfits`; times `lock_1`, `lock_2`, `answer_wait`, `whole`, `holds`, each with `count`, `longest_ns`, `middle_ns` (at most 1/64 too large) |
| `error` | Windows refused something that can't fail | `error` |
| `end` | last | `code`, `reason`, `skipped` |

Members of `call` (G-906); one that doesn't apply is missing:

| Member | Meaning |
|---|---|
| `call`, `cmd`, `kind` | running number; `call` or `bulk`; `queued`, `question` or `empty` |
| `hex`, `length` | the text up to its first byte 0 |
| `result`, `result_hex`, `word` | the result; `word` if it is one of the fixed ones (G-307). `result` is `null` if the game has ended itself |
| `error_number` | Windows' number behind `TFAR ERR` |
| `lock_1`, `lock_2` | the two waits for the lock: `outcome` (`granted`, `timeout`, `abandoned`, or `error` if Windows refused the wait itself), `begin_ns`, `wait_ns` |
| `server_heartbeat`, `alive` | what the game saw, and how it judged that (G-203) |
| `slot`, `settings` | the queue slot that the text went into; the settings byte, if the game read it (G-304) |
| `answer` | `signalled`, `begin_ns`, `wait_ns`, and the `length` that stood in the answer slot |
| `names`, `items`, `fits` | for a bulk question: whether the answer has as many items as the question has names (G-505). Missing if no signal came |
| `lost` | `lock`, `abandoned`, `full` or `too_long` |
| `heartbeats` | every heartbeat that this call wrote |
| `steps` | the finished steps in their real order, with their times |
| `holds` | begin and end of each hold. Both times lie inside the hold. With `kept` the game doesn't give the lock back (G-404) |
| `begin_ns`, `whole_ns` | the beginning of the call and its length |

### Codes

| Code | Meaning |
|---|---|
| 0 | the input was closed |
| 2 | a wrong switch |
| 3 | an error: Windows refused something that can't fail |
| 4 | a question that was too long (G-504). The lock is left abandoned on purpose |

## testserver

It does single steps on command and writes down what it sees (conformance, section 5). It isn't the other server of the specification.

| Switch | Effect |
|---|---|
| `-texts FILE` | writes every text that the server takes into this file |

**The file of texts:** one entry behind the other, in the order in which the server took them. An entry is one byte for the kind, `Q` for a question and `M` for a queued message, then the length of the text as 4 bytes with the lowest first, then the bytes of the text. A text whose length in the memory is above 2,044 has no bytes here; the record `text` gives its length.

### Commands

Each command has an `id`, which comes back in its record, and a `hand`. A hand is a thread of its own that does one thing after the other, and different hands don't wait for each other. So one hand can keep the lock while another looks at the memory. The objects are called `request_event`, `answer_event`, `lock` and `memory`.

| Command | Members | Effect |
|---|---|---|
| `create` | `what`: a list of objects; `size`; `security` as SDDL; `kind`: another kind of object under this name | creates or opens them. `existed` lists those that were there. If one is replaced, `beat` and `serve` end |
| `close` | `what` | ends `beat` and `serve`, then closes them |
| `event` | `what`: one event; `do`: `set`, `reset`, `look` or `wait`; `wait_ms` | `signalled` in the record |
| `lock` | `wait_ms` | `outcome`: `granted`, `timeout` or `abandoned` |
| `unlock` | | gives the lock back. `at_ns` is the time before that and `released_ns` the time after it |
| `die` | | ends the hand's thread. If it has the lock, the lock is abandoned |
| `write` | `size`, `count`, `game_heartbeat`, `server_heartbeat`, `server_age_ms`, `settings`, `question_length`, `answer_length` | writes the given fields, without the lock |
| `read`, `place`, `bytes` | `place`: a number from 0 to 300; `from`, `to` | the header and the two slots; a queue slot; raw bytes |
| `fill` | | a pattern in the whole memory |
| `snapshot`, `compare` | `name` | keeps a copy; lists what has changed since then, field by field |
| `take` | | takes the question and the queue in one hold. A record `text` for each |
| `answer` | `text` or `hex`; `silent` for no signal | text, length, signal |
| `beat` | `every_ms`, 0 to stop | renews the server's heartbeat |
| `serve` | `every_ms`, 0 to stop; `text` or `hex`; `delay_ms`; `mute` | takes what comes and answers questions, by itself with an answer that fits |
| `sleep`, `clock` | `wait_ms` | waits; nothing |

Every command is answered by a record of its own name, or by `error` with `error` and `error_number`. It ends with code 0 when its input closes, with 2 after a wrong switch, and with 3 if the file of texts couldn't be written.
