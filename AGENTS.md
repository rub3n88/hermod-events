# Working on Hermod

For anyone, person or agent, who changes this repository. Read [README.md](README.md) first: it explains what Hermod does from the outside. This file explains how to change it without breaking what it promises.

## What Hermod is

One program that receives events from any service, checks who sent them, stores them, and gives each one to the targets its owner chose, with the owner's instructions. It favours no service and no agent.

## What it is not

- **Not a workflow engine.** No steps, branches, loops or visual editor.
- **Not a catalogue of connectors.** A service is a few lines of configuration. When that is not enough, a separate program sends events to Hermod.
- **Not a rules language.** Source, type, and fields equal to a value: text, a whole number, or true or false. Anything subtler, decimals included, goes in a `program` target, or in the `only_if` of any target.
- **Not an agent.** It never calls a model and never judges whether the work was done well.
- **Not a hosted service.** No accounts, organisations or web panel.

## Promises that must not be broken

A change that weakens one of these is not a detail of implementation. Stop and ask the maintainer.

1. **Confirm only after storing.** A 2xx answer means the event, and what has to be delivered of it, would survive a power cut. If it cannot be stored, the answer is 503. One exception: when a service reuses an identifier with other content, the answer is also 2xx, only the first content is kept, and Hermod warns.
2. **What is uncertain is not repeated by itself.** If an attempt may have arrived, it is `uncertain` and a person decides. Only what certainly did not arrive is tried again, and that needs proof: a missing or unknown answer is not proof. A program gives it by ending with 75, so it must have done nothing and left nothing running.
3. **Write before acting.** `Begin` is recorded before the target starts, `Finish` after it ends. Nothing else is delivered to that target until the result is written. Only one thing runs before `Begin`: the owner's `only_if`, which must only look. It can run again without harm, so a death there leaves nothing uncertain. Only its main process decides, and only its exit code for skipping sets an event aside: any failure makes it wait. What it leaves running may overlap with the next one.
4. **Nothing in an event chooses** the target, the program, the instructions or the permissions. Only the owner's configuration does.
5. **Check the signature over the exact bytes,** before parsing them. Never translate the stored content.
6. **What comes from outside is marked as outside.** In the text for an agent, it stays inside the marked block, as one JSON value. The only exception is the JSON of `input = "json"` and `only_if`: it is data for a program without a model, so it has no marked block and never the owner's instructions, and the README says which of its fields come from outside.
7. **Nothing disappears in silence.** Rejected, expired, uncertain, skipped and unrouted events are kept for a time and shown. If the owner has an `alert`, what needs a person is noted in the same transaction as the result, and Hermod tries to tell it, less and less often, until the alert ends with 0. So it may be told twice, also after the event itself has been deleted. It is given up only 30 days after it was noted, or at a start without an `alert`, and the log says how many there are before they are deleted. An alert changes nothing about which events are delivered, taken as duplicates or deleted, never causes another alert, and carries nothing that the sender chose.
8. **Hermod never writes the body of an event or a secret** in its log, in errors, or in the `Detail` of a result. An address with a secret in it counts as a secret. The number, the source and the type do appear in the log, and the type may come from the body. This promise does not cover what a target, its `only_if` or the `alert` prints, which goes to the same terminal, or the arguments of the Orca command.
9. **Only a loopback address.** Hermod does not listen on the network.
10. **An unknown setting is an error.** A mistyped limit must not be ignored.

"Exactly once" is not one of them, and must not be claimed anywhere.

## Design principles

- Fewer parts. A new process, dependency, setting or command has to earn its place with a real need, not a possible one.
- One general mechanism before several special ones. Ask first: "could this be a `program` target, or a separate program that sends events?"
- Safe by default, and explicit when it is not.
- Say what happened and what to do next. Every message to the owner should help them decide.

## Map of the code

| Folder | What it does |
|---|---|
| `cmd/hermod` | The entry point, and the tests that kill the real process |
| `internal/cli` | The commands. The only place that knows every kind of target |
| `internal/config` | Reads and checks `config.toml` and the secrets |
| `internal/receive` | The HTTP entrance |
| `internal/signature` | Ways of signing: checks them, and signs test events |
| `internal/event` | What an event is, and how to find a field in it |
| `internal/rules` | Which targets receive an event |
| `internal/store` | The SQLite file: events, deliveries, attempts, and what an alert has not told yet |
| `internal/deliver` | The delivery loop, the hourly limit, and the text or JSON a target receives (`render.go`) |
| `internal/program`, `internal/orca` | The kinds of target. `program` also runs `only_if`, for any kind, and the `alert` |
| `internal/alert` | Tells the owner what needs a person: when, how much at once, and the text |
| `internal/crash` | Marks where the crash tests kill the process. Does nothing in a normal build |
| `scripts` | What a release needs: the licences of the dependencies, the programs and the notes. See [docs/releasing.md](docs/releasing.md) |
| `docs/actions.md` | A design, not code. None of it is built |

An event travels like this: `receive` checks it, `rules` picks the targets, `store` saves both in one transaction, and the service gets its answer. Apart from that, `deliver` takes the oldest waiting one for each target, asks its `only_if` if there is one, renders the text and calls the target.

`receive` and `deliver` do not know each other or the database. They talk to small interfaces (`Inbox`, `Mailbox`, `Journal`, `Destination`) so that they can later run on different machines. Do not join them.

## Build and test

You need Go 1.26 or later. If you do not have the exact version named in `go.mod`, the first command downloads it.

```sh
go build -o hermod ./cmd/hermod     # the program
go test ./internal/...              # quick, while you work
gofmt -l .                          # must print nothing
go vet ./...
go vet -tags crashtest ./...        # also the code that only the crash tests use
go test -race ./...                 # everything, crash tests included
```

On a computer that is busy with other work, add `-p 1` to the tests.

To kill the process at one step only:

```sh
go test -run 'TestKilledAtEachStep/before-delivery' ./cmd/hermod
```

To try the program, use a folder that you can throw away, never your real one:

```sh
export HERMOD_DIR="$(mktemp -d)"
./hermod init
./hermod test hello --dry-run
```

The tests must not need the internet, an account, an agent or Orca. They do use loopback addresses. Use pretend programs, as the current ones do.

## Style

- **Everything in English**: code, comments, messages, documents, branches, commits and pull requests. Plain words and short sentences: many readers are not native speakers.
- Standard Go. Prefer the standard library. A new dependency needs a reason in the pull request, a licence compatible with Apache-2.0, and must build with `CGO_ENABLED=0`. After any change in `go.mod`, run `sh scripts/licenses.sh` and read what changes in `THIRD_PARTY_LICENSES.txt`.
- Comments say **why**, or state a promise. They do not repeat the code.
- Errors say what is wrong and, when it helps, what to run. Lower case, no final full stop.
- Tests check behaviour that matters to the owner. The name or a comment says which.
- Commit titles start with a verb and say what changes: "Deliver to a program or to an Orca chat".

## Adding a source

1. **Try configuration first.** Many services work with `hmac-sha256` and the right `header`, `prefix` and `encoding`. Then there is nothing to program.
2. **If the service must be polled, asks for a handshake, or needs a login**, write a separate program that sends events to Hermod signed with [Standard Webhooks](https://www.standardwebhooks.com). It does not belong in this repository.
3. **If it only signs in another way**, and other people would use it, add a `Scheme` in `internal/signature`, with `Verify` and `Sign`. Choose it in `source.build`, in `internal/config/config.go`. Test it with an example computed outside this code, such as the one in the service's own documentation. Cover a changed body, a wrong key, a missing header and an old timestamp if there is one.
4. Add it to the table in the README.

A commented example in `internal/cli/config.example.toml` has to work once uncommented. `TestExamplesInConfiguration` checks that, and counts the examples.

## Adding a kind of target

1. **Try `program` first.** A script of a few lines can call almost anything.
2. If the target can say more than an exit code can, write a package `internal/<name>` with a `New` function and a type that implements `deliver.Destination`.
3. `Deliver` returns `Uncertain` unless it is sure. `NotNow` means that it certainly did not arrive.
   - `NotLaunched` is a separate decision, for the hourly limit. Set it only when it is certain that nothing was started. A program that ends with 75 is `NotNow`, but it was launched and counts.
   - `Check` sends nothing.
4. Add it to `kinds`, in `internal/cli/cli.go`.
5. Test each outcome, a lost answer included, with a pretend service.
6. Document its settings in the README.

## Changing what is stored, or the steps of a delivery

- A change in the tables needs a new `user_version` and a migration that keeps the data.
- A new step between receiving and finishing, or in an alert, needs a `crash.At` mark and a row in `TestKilledAtEachStep`.
- A crash test that fails now and then has found something. Do not run it again until it passes: find out why.

## What is not accepted

- Repeating an uncertain delivery automatically, whatever the setting is called.
- Letting an event choose where it goes or what may be done.
- Code for one person's setup, or for a service that only its author can reach.
- Another database, a queue, a web panel, a plugin system or a rules language.
- Documents that describe something not built as if it were. Designs say so in their first line.

## Privacy of this repository

Treat every file, branch name, commit message, pull request and issue as public and permanent.

- No real names, customers, email addresses, phone numbers, computer names, private addresses, home folders, chat identifiers or internal projects.
- No real events. Examples and tests use invented data and reserved names, such as `example.com`.
- No secrets, not even expired ones.
- The author's name and email in a commit are public too. Look at `git config user.email` before committing, and do not change it on your own.

## Done means

- [ ] It does what was asked, and nothing else.
- [ ] `gofmt -l .` prints nothing, and both `go vet` commands and `go test -race ./...` pass.
- [ ] New behaviour has a test that fails without the change.
- [ ] The README, the example configuration and the `--help` texts say the same as the code.
- [ ] [CHANGELOG.md](CHANGELOG.md) has a line, if an owner would notice the change.
- [ ] The promises above still hold, or the pull request says which one is in question.
- [ ] Nothing private is in the files, the commits or the pull request.
- [ ] The pull request says what was checked and **what was not**.

What comes next is in [docs/roadmap.md](docs/roadmap.md).
