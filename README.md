# Hermod

Events from any service, delivered to your agents.

A service sends a webhook. Hermod checks its signature, stores it, and gives it to the right agent with your instructions. If the agent is not available, the event waits. If something is cut off halfway, Hermod says so instead of repeating it behind your back.

It is one program with one SQLite file. No account, no server, no other database.

> **Early days.** Hermod works on a single computer, and the configuration may still change from one version to the next. macOS 13 or later, and Linux, on arm64 or amd64.

## Install

At the end, you are in the folder that has `hermod`, and the rest of the guide goes on there.

### Download it

If there is one for your computer in [Releases](https://github.com/rub3n88/hermod-events/releases). `uname -sm` says which computer you have:

| `uname -sm` | File |
|---|---|
| `Darwin arm64` (Mac with an Apple chip) | `hermod-darwin-arm64` |
| `Darwin x86_64` (Mac with an Intel chip) | `hermod-darwin-amd64` |
| `Linux aarch64` | `hermod-linux-arm64` |
| `Linux x86_64` | `hermod-linux-amd64` |

Write your file in the first line:

```sh
file=hermod-darwin-arm64
url=https://github.com/rub3n88/hermod-events/releases/latest/download
curl -fLO "$url/$file.tar.gz"
curl -fLO "$url/SHA256SUMS"
grep "$file" SHA256SUMS | shasum -a 256 -c
```

The last line must say `OK`. If it does not, delete the file and do not run it. On a Linux without `shasum`, use `sha256sum -c`. The sum shows that you have the file of the release, not who made it.

```sh
tar -xzf "$file.tar.gz"
cd "$file"
./hermod version
```

Now go on with [your first event](#your-first-event).

**On macOS**, the program has no Apple developer certificate, and Apple has not checked it. Downloaded and opened in a terminal, as above, it started normally on macOS 27. If you use a browser and the Finder, macOS may refuse to start it. If the sum is right and you trust this project, you can allow **this program only**: try to start it, and then choose **Open Anyway** in System Settings, under Privacy & Security, as [Apple explains](https://support.apple.com/en-us/102445). Do not turn off any protection of the system for Hermod: you can also build it yourself.

### Build it from the code

You need [Go](https://go.dev/dl/) 1.26 or later. The first build downloads the libraries and, if yours is older, the version of Go named in `go.mod`. In a copy of this repository:

```sh
go build -o hermod ./cmd/hermod
```

## Your first event

**1. Create the configuration:**

```sh
./hermod init
```

It goes in `~/.hermod`, and already works. Use `--dir <folder>` or `HERMOD_DIR` for another place.

**2. Start it**, and leave it running:

```sh
./hermod up
```

It stops when you close that terminal, and then it receives nothing. That is fine for trying it. To keep it always on, see [Keep Hermod running](docs/always-on.md).

**3. Send an example event** from another terminal. It opens in your home folder, so first go with `cd` to the folder that has `hermod`:

```sh
./hermod test hello
```

The first terminal prints the text an agent would have received. This one says `Stored as event 1`. Look at what happened:

```sh
./hermod events
./hermod show 1
```

**4. Give it to an agent.** A target can be any program that reads text. This one uses Claude Code; without it, write `["cat"]` instead of `["claude", "-p"]`.

```sh
cat >> ~/.hermod/config.toml <<'END'

[[rule]]
source = "hello"
types  = ["greeting"]
to     = ["assistant"]

[target.assistant]
kind         = "program"
command      = ["claude", "-p"]
instructions = "Answer the greeting in one line."
fields       = ["message"]
END
```

See the exact text first, without starting any agent or spending anything. There are two, because both rules match the greeting: one for `printer` and one for `assistant`.

```sh
./hermod test hello --type greeting --dry-run
```

When you like it, restart `./hermod up` (Ctrl-C, and start it again) and send it for real:

```sh
./hermod test hello --type greeting
```

The terminal of `./hermod up` shows the text from `printer` and the answer from `assistant`. If anything goes wrong, `./hermod doctor` looks for the usual problems.

## Receive from a real service

This example is for GitHub. It goes on in the same folder.

**1. Make a secret**, in a file only you can read:

```sh
(umask 077; head -c 32 /dev/urandom | base64 > ~/.hermod/secrets/github.secret)
```

If the service gives you its own secret, save that one instead: run `(umask 077; cat > ~/.hermod/secrets/<name>.secret)`, paste it, press Enter, and then Ctrl-D.

**2. Add the source, a rule and a target.** Without Claude Code, write `["cat"]` here too:

```sh
cat >> ~/.hermod/config.toml <<'END'

[source.github]
verify    = { kind = "hmac-sha256", header = "X-Hub-Signature-256", prefix = "sha256=" }
secret    = "file:secrets/github.secret"
id_from   = "header:X-GitHub-Delivery"
type_from = "header:X-GitHub-Event"

[[rule]]
source = "github"
types  = ["issues"]
where  = { action = "opened" }
to     = ["triage"]

[target.triage]
kind         = "program"
command      = ["claude", "-p"]
instructions = "Summarise this issue in one line and suggest a label. Do not change anything."
fields       = ["issue.title", "issue.body", "issue.html_url"]
END
```

Restart `./hermod up`: it only reads the configuration when it starts.

**3. Try it with an example**, which shows what the agent would read:

```sh
./hermod test github --type issues --file examples/github-issue.json --dry-run
```

`--file` uses the content as it is. Here the file supplies `action` and a header supplies the type. If a source reads the type or identifier from the content, any `--type` or `--id` you give must match the corresponding field in the file. Hermod checks this before showing or sending the event.

**4. Open the way in.** Hermod only listens on your own computer. To receive from the internet, put a tunnel in front that publishes `/in/github` and nothing else. For example, with [Tailscale](https://tailscale.com/docs/features/tailscale-funnel):

```sh
tailscale funnel --set-path /in/github http://127.0.0.1:8787/in/github
```

It shows the public address, and publishes it until you press Ctrl-C. The first time, it can take a few minutes to work. The address includes the name of your computer, and stays in the public register of certificates. With any tunnel, check from outside that the address without `/in/github` does not reach Hermod.

In the settings of the repository on GitHub, add a webhook with the address `https://<your tunnel>/in/github`, the content type `application/json`, and the secret you made.

### Ways to check who sends

| `verify` kind | For | Settings |
|---|---|---|
| `standard-webhooks` | [Standard Webhooks](https://www.standardwebhooks.com), and your own programs | None. The identifier comes from `webhook-id` and the type from the `type` field |
| `hmac-sha256` | GitHub, Holded and many others | `header`, `prefix`, and `encoding`: `"hex"` (default) or `"base64"` |
| `none` | Services that do not sign | The secret, of 24 characters or more, becomes the end of the address: `/in/<name>/<secret>`. Events are marked as not verified, also for the agent |

`hermod doctor` warns if an HMAC secret is shorter than 24 bytes. A service that gives you a shorter secret still works.

`id_from` and `type_from` say where the identifier and the type are: `"header:Name"` or `"body:path.to.field"`. Without an identifier, duplicates cannot be recognised, and the event is marked.

## Rules and targets

A rule compares the source, the type, and fields with an exact value. The value in a rule can be text, a whole number, `true` or `false`. Rules do not allow decimals or exponential notation such as `1e2`. Numbers are compared exactly. A rule with `100` matches `100`, `100.0` and `1e2` in an event, and two long identifiers never match by rounding. All matching rules count, and each target gets the event once. An event that matches no rule is not delivered to anybody, but it is kept: `hermod events --state unrouted`.

| Setting of a target | Meaning | Default |
|---|---|---|
| `kind` | `"program"` or `"orca"` | |
| `instructions` | What you want done. Only you write this. Not with `input = "json"` | |
| `fields` | What the agent sees of the content, such as `"customer.name"` or `"lines.0.price"`. `["*"]` is everything. Not with `input = "json"` | Nothing |
| `max_per_hour` | Launches per hour, whatever their result. The rest wait | 10, or 600 with `input = "json"` |
| `timeout` | After this, the attempt is interrupted and uncertain | `"30m"` |
| `only_if` | A program of yours that decides, for each event, [if it is delivered](#let-a-program-decide-first) | Everything is |

**`program`** runs `command`, without a shell. It has two settings of its own:

| Setting | Meaning | Default |
|---|---|---|
| `dir` | The folder where the program starts. For an agent such as Claude Code, it can decide which instructions and permissions it loads | Where you started `hermod up` |
| `input` | What goes in through standard input: `"text"`, for an agent, or `"json"`, only for a [program without a model](#a-program-without-a-model) | `"text"` |

A relative `dir` starts from the folder of the configuration, like the secrets; `~` is not expanded. With `dir`, a relative path in `command`, such as `"./save.sh"`, starts from `dir`. If the folder is missing or you may not enter it, `hermod doctor` says so, the event waits, and the attempt does not count for `max_per_hour`.

The program also gets these variables:

| Variable | Value |
|---|---|
| `HERMOD_EVENT` | The number of the event |
| `HERMOD_DELIVERY` | The number of the delivery, the same on every attempt |
| `HERMOD_DIR` | The absolute path of the folder in use, also with `--dir`. So `hermod show $HERMOD_EVENT --body` works from the program, in any folder, if `hermod` is in its `PATH` |

The exit code says what happened:

| Exit code | Meaning |
|---|---|
| 0 | Accepted |
| 75 | Not now: try again later |
| Any other | Rejected: set aside, and go on with the next one |

Use 75 only if the program did nothing and left nothing running: Hermod will start it again. Each start counts for `max_per_hour`, also those that end with 75.

**`orca`** writes to an existing chat of [Orca](https://github.com/stablyai/orca), with `chat = "orca_session_id:…"`. If the `orca` command is not in the `PATH`, set `orca_command` to where it is. The text travels in the arguments of that command, so other programs on the computer can see it while it runs: choose `fields` with that in mind. `delivered` means that the chat took the message: if the agent is busy, it waits in the queue of the chat, and Hermod goes on with the next event.

If Orca is closed or the chat does not exist, Orca says that it sent nothing: the event waits, and the attempt does not count for `max_per_hour`. Without such a clear answer, the event is `uncertain`. That includes an Orca that has never been opened on this computer: open it once before you start, and repeat by hand what was left uncertain, with `hermod replay <event>`.

### A program without a model

With `input = "json"`, the program gets the event as data. **Do not give this JSON to an agent**: it has neither your instructions nor the marks around what comes from outside. For an agent, use `"text"`.

A program of your own may use this JSON to write the text for an agent. Then it has to do what Hermod does with `"text"`: keep your instructions apart, and put what comes from outside in a marked block of its own, announced as information. It also has to check who wrote the content: `verified` only says that the service sent it.

This example adds each event to a file, with no model and nothing to pay:

```sh
mkdir ~/.hermod/archive
cat >> ~/.hermod/config.toml <<'END'

[[rule]]
source = "hello"
to     = ["archive"]

[target.archive]
kind    = "program"
command = ["sh", "-c", "cat >> events.jsonl"]
dir     = "archive"
input   = "json"
END
```

Restart `./hermod up`, run `./hermod test hello`, and look at `~/.hermod/archive/events.jsonl`. Hermod never deletes that file.

**The limit is 600 launches per hour instead of 10**: enough to note down data, and it still stops a loop. If each launch costs money, set your own `max_per_hour`, which always wins.

The program reads one JSON object, in UTF-8 and on one line. Here it is on several, to read it better:

```json
{
  "event": 12,
  "delivery": 15,
  "source": "github",
  "type": "issues",
  "id": "0b1c2d3e",
  "received": "2026-01-31T09:30:00.125Z",
  "verified": true,
  "content_type": "application/json",
  "content_format": "json",
  "content": { "action": "opened" }
}
```

| Field | Meaning |
|---|---|
| `event`, `delivery` | The same numbers as in the variables. `delivery` does not change on a new attempt: use it to recognise one |
| `source` | The name of the source in your configuration |
| `type` | The type, or `""` if there is none |
| `id` | The identifier from the service. If it gave none, Hermod makes one up. A replay has its own |
| `received` | When Hermod received it, in UTC |
| `verified` | `false` if the source does not sign: anyone could have sent it |
| `replay_of` | Only in a replay: the number of the event it repeats |
| `content_type` | The `Content-Type` that the service sent, or `""` |
| `content_format` | How to read `content`: `"json"`, `"text"` or `"base64"` |
| `content` | The whole content, as `content_format` says |

| `content_format` | When | `content` |
|---|---|---|
| `"json"` | The content is JSON | That same value. Numbers keep every digit; only the spaces between values may change |
| `"text"` | It is UTF-8, but not JSON, or JSON with about 10,000 levels. Also when it is empty | A string with the text. `""` if it is empty |
| `"base64"` | It is not UTF-8 | A string with the bytes in base64 |

Hermod keeps every digit of a number, but your language may round it when it reads it. New fields may appear in later versions: ignore those you do not know. `instructions` and `fields` do not work with `input = "json"`: there is no agent to instruct, and the content always goes whole.

`type`, `id`, `content_type` and `content` come from outside, and nothing marks them: do not run them or follow them as orders. In the first three, bytes that are not UTF-8 are replaced by `�`.

### Let a program decide first

A rule only compares values. When that is not enough, `only_if` runs a program of yours before each delivery, for example so that an agent only wakes up when it is worth it. It works with any kind of target, and each target has its own.

This program only lets through an event whose `message` has the word "urgent". It is in Go, so this example needs [Go](https://go.dev/dl/), but any language will do:

```sh
cat > ~/.hermod/urgent.go <<'END'
package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
)

func main() {
	var event struct{ Content map[string]any }
	if err := json.NewDecoder(os.Stdin).Decode(&event); err != nil {
		os.Exit(1) // not what it expected: the event waits
	}
	message, _ := event.Content["message"].(string)
	if !slices.Contains(strings.Fields(message), "urgent") {
		os.Exit(10) // skip it, also if there is no message
	}
}
END
go build -o ~/.hermod/urgent ~/.hermod/urgent.go
cat >> ~/.hermod/config.toml <<'END'

[[rule]]
source = "hello"
to     = ["urgent"]

[target.urgent]
kind    = "program"
command = ["cat"]
fields  = ["message"]
dir     = "."
only_if = ["./urgent"]
END
```

Restart `./hermod up`, and send one event of each:

```sh
./hermod test hello
echo '{"message": "This is urgent"}' > urgent.json
./hermod test hello --file urgent.json
```

After a moment, `./hermod events` shows that the first is `skipped` for `urgent`, and the second is `delivered`. The example looks for that exact word between spaces: neither "nonurgent" nor "urgent!" counts.

| Exit code of `only_if` | Meaning |
|---|---|
| 0 | Deliver it |
| 10 | Skip it: this target will not get it |
| Any other, a signal, more than 30 seconds, or a program that cannot start | No answer: the event waits, and `only_if` runs again later |

**An event is never skipped by mistake, as long as 10 only means "skip it".** The example uses it in one place, after reading the event without errors. In a script, do not write `|| exit 10`, which would skip the event after any failure. Do not pass on the exit code of another program either: a few use 10 for a failure of their own.

- **It must only look.** It can run more than once for the same event: after a failure, before each new attempt, or if Hermod stops. So it must not send, write or change anything that matters.
- **Only its main process decides**, when it ends. If it leaves something running, that may overlap with the next one.
- **What it gets.** The [same JSON](#a-program-without-a-model) as with `input = "json"`, also when the target gets text, and the same variables. **Do not give it to an agent.** It cannot change what the target receives, and what it prints goes to the terminal of `hermod up`.
- **Where it starts.** In the `dir` of its target. Without one, and always for `orca`, where you started `hermod up`.
- **The limit.** Running it does not count for `max_per_hour`, and neither does a skipped event. When the target has reached its limit, `only_if` does not run: the event waits first.
- **While it gives no answer**, the events behind also wait, as with any other wait, and `expires` still counts. `hermod show <event>` says why.

## What it promises

**An event confirmed to the service is on disk.** Hermod answers 2xx only after storing it. If it cannot, it answers 503 so that the service sends it again. There is one exception: if a service reuses an identifier with other content, Hermod also answers 2xx, keeps only the first content, and warns.

**Nothing is repeated behind your back.** Every delivery ends in one of these states:

| State | Meaning | What Hermod does |
|---|---|---|
| `delivered` | The target accepted it. Not that the work was done well | Nothing more |
| `skipped` | The `only_if` of the target decided not to deliver it | Nothing more |
| `waiting` | It has not arrived, for certain | Tries again: after 5 seconds, then longer, up to 5 minutes |
| `rejected` | The target refused it | Sets it aside and warns |
| `uncertain` | It was cut off halfway: it may have arrived | Warns, and **does not repeat it** |
| `expired` | It waited too long: 7 days, or the `expires` of its rule | Sets it aside and warns |

To repeat one, `hermod replay <event>`. It asks first if the event, or an earlier replay of it, may have arrived already. It refuses while one is still on its way, or if the content has been deleted. If the target has an `only_if`, it decides again, also with `--to`, and may skip the event.

The warnings are in the output of `hermod up`; `hermod events` and `hermod doctor` show them later. If nobody is looking at that output, let Hermod [alert you](#get-an-alert).

- **Order.** Each target gets one event at a time, in order of arrival. While the oldest one has to wait, so do the ones behind it.
- **Duplicates.** Two events with the same source and identifier are the same one, for 30 days. They are stored and delivered once.
- **If Hermod is killed**, a program it had started may go on for a while, and the next event may start before it ends.
- **"Exactly once" is not promised.** With other people's programs in between, nobody can.

The tests kill the real process at every step, and at random moments, to check all this.

## Get an alert

`alert` is a program of yours that Hermod runs when a delivery ends `uncertain`, `rejected` or `expired`. It can show a notification, send an email, or whatever you want. What Hermod tries again by itself, and what is `skipped`, give no alert.

This one shows a notification on macOS:

```sh
cat > ~/.hermod/alert.sh <<'END'
text=$(head -n 4)
osascript -e 'on run argv' -e 'display notification (item 1 of argv) with title "Hermod"' -e 'end run' "$text"
END
```

On a Linux desktop, write `notify-send Hermod "$text"` instead of the line with `osascript`. On a computer without a screen, use a command that sends you a message, such as `mail`.

Then open `~/.hermod/config.toml` and add this line **above the first `[ ]`**, next to `listen`:

```toml
alert = ["sh", "alert.sh"]
```

**Try it** with a target that always refuses:

```sh
cat >> ~/.hermod/config.toml <<'END'

[[rule]]
source = "hello"
types  = ["alert-check"]
to     = ["alert-check"]

[target.alert-check]
kind    = "program"
command = ["false"]
END
```

Restart `./hermod up`, and send it an event. The alert comes in a few seconds:

```sh
./hermod test hello --type alert-check
```

Then remove that rule and that target, and restart. `hermod doctor` goes on counting the rejected event until its record is deleted, after 30 days.

The program starts in the folder of the configuration, without a shell, and gets `HERMOD_DIR`. It reads this from standard input:

```
2 deliveries need a person: 1 uncertain, 1 rejected
event 12 from github to triage: uncertain, 2026-01-31 09:30:00
event 9 from hello to alert-check: rejected, 2026-01-31 09:28:41
To know more: hermod show 12
```

- **Nothing in it comes from outside.** The numbers are from Hermod, and the names from your configuration. The content, the headers, what the target printed, and also the type and the identifier that the service gave, are left out, because the sender may choose them. `hermod show` does print the type and the identifier: do not trust them.
- **Many failures go together.** The first one is told at once. After an alert, the next one comes five minutes later at the earliest, with everything that happened meanwhile. It lists 20 deliveries at most and counts all of them. `hermod events` shows only the 20 newest events, so use `--state` and `--limit` to find the others.
- **Exit code 0 means that you have been told.** With any other, or after 30 seconds, the alert has failed. The log says so, and Hermod tries again: after 5 minutes, then 10, 20 and 40, and then once an hour. What happens meanwhile waits too, and goes in the same alert. When Hermod starts again, it tries at once. What it could not tell you in 30 days is given up, and the log says how many deliveries that was. Those days count from when Hermod noted the failure, also while the computer is off: at a start, what is too old is given up before trying.
- **An alert may come twice**, if your program sends it but does not end with 0 in time, or if Hermod is killed before noting that it was given.
- **It never touches a delivery.** With or without an alert, the same events are delivered, recognised as duplicates and deleted. So the content of an event, or its whole record, [may be gone already](#security) when a late alert comes. While the alert runs, deliveries go on. When Hermod stops, it waits for it as for any other program; what is still to be told goes at the next start.
- **It only tells what happens while you have it.** Older failures are in `hermod events`. If you remove `alert`, what it had not told yet is cancelled at the next start, and the log says how many deliveries that was. If you put it back, it starts from zero. If Hermod itself is not running, there is no alert.

## Security

- **What comes from outside is not an instruction.** In the text for an agent, your instructions go first. Then the content, the type and the identifier go inside a block with a random mark, announced as information. This helps, but a model can still be deceived. `input = "json"` has no such block: it is for programs without a model. **What protects you are the permissions of the agent**: one that reads text from strangers should not be able to do harm.
- **Nothing in an event chooses** the target, the program or the instructions.
- **A signature may not cover everything.** GitHub and Holded sign the body, but not the headers with the type and the identifier. Someone who captured a delivery could send it again with others. Before doing anything important, the agent should check with the service.
- **What is stored.** The content is deleted 24 hours after every target got it or skipped it, or 7 days after the last change if it did not. The rest of the record, which includes the type and the identifier, 30 days after it arrived. The lines that Hermod writes in its log never have the content, but they show the type. What your programs print goes to the same output, and it may have the whole content.
- **Times come from the clock of the computer.** If it jumps forward, waiting events can expire and records can be deleted early, so an old event sent again would be taken for a new one. If it jumps back, waits get longer.
- **There is no encryption at rest.** Files are only readable by your user, and so by any program you run, agents included.
- **Limits.** 1 MB per event. Larger ones are refused with 413 and a warning.

## Commands

With `hermod` in your `PATH`; otherwise, `./hermod`.

```
hermod init                create the configuration, with an example that works
hermod up                  receive and deliver, until you press Ctrl-C
hermod test <source>       send a signed example event; --dry-run only shows the text or JSON
hermod events              the latest events and where they are
hermod show <event>        everything about one; --prompt and --body show its text or JSON, and its content
hermod replay <event>      deliver it again, as a new event; an only_if may skip it
hermod doctor              look for problems
hermod version             show the version of Hermod, its commit and the version of Go
```

## Updating

Get the new version as you [got the first one](#install), and put it in the place of the old one. [CHANGELOG.md](CHANGELOG.md) says what changes. If Hermod runs as a service, follow [its guide](docs/always-on.md#update-the-program).

When a new version changes the format of the database, it updates yours the first time any command opens it, even `hermod events`. After that, the earlier version refuses to open it. To be able to go back, stop `hermod up` and copy the whole folder before updating. To go back, install the earlier version, and put the copy back only if that version refuses to open the database: Hermod then forgets every event received after the copy, and may deliver again what was waiting in it.

## Where it is going

1. **One computer.** This is what there is.
2. A first public version, for one computer: 0.1.0.
3. A server that is always on, and computers that collect their events when they wake up.
4. [Actions](docs/actions.md): agents acting on other services, within your limits.

## Development

```sh
go vet ./...
go test -race ./...
```

The tests use a pretend Orca command. See [Contributing](CONTRIBUTING.md) for all the checks that run on Linux and macOS.

Receiving (`internal/receive`), storing (`internal/store`) and delivering (`internal/deliver`) only know each other through small interfaces. Adding a kind of target means writing one package and adding one line to `internal/cli/cli.go`.

[Apache License 2.0](LICENSE). The program contains code from other projects, with [their own licences](THIRD_PARTY_LICENSES.txt).
