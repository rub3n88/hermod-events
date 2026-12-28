# Roadmap

Where Hermod is and where it may go. **Only phase 1 is built.** The rest is a direction, not a promise, and has no dates.

| Phase | What you get | Finished when |
|---|---|---|
| **1. One computer** | Receive, check, store and deliver on one computer | Killing the process at any step loses nothing confirmed and repeats nothing in silence |
| **2. First public release** | Versions, programs to download and guides, for one computer | Somebody new receives a first event in ten minutes, without help |
| **3. A server and several computers** | A server that is always on, and computers that collect their events when they wake up | A computer that was off all night receives everything. The key of one computer does not open the events of another. With a full disk, events are refused and nothing breaks |
| **4. Actions** | Agents acting on other services, within the owner's limits | Cutting it off at any step never does an action twice in silence, and what is not allowed is refused |

## Phase 1: what is left

Nothing. The last point was to receive real deliveries from GitHub. It was tried by hand on macOS on 28 December 2026, through a tunnel:

- `ping` and `label` events with a good signature were stored, and answered with 200. They reached a `program` target with `input = "json"`.
- A request without a signature, or with a false one, got 401.
- A delivery that GitHub sent again was recognised as a duplicate, and not delivered twice.

An agent with a real issue has not been tried. A real Orca chat has been tried by hand. The automatic tests use computed signatures and a pretend `orca` command.

## Phase 2: where it is

Ready in the repository:

- A tag builds the programs for macOS and Linux, with their sums and licences, and leaves them in a draft. [How to release](releasing.md) has the steps.
- Guides to install Hermod, to receive from a real service, and to keep it running.

What is left:

- Publish the first version, 0.1.0.
- Somebody new follows the README, and receives a first event in ten minutes, without help.

There is no installer: it is one file to download. There are no packages for Homebrew, no container images and no Apple signature either.

## Phase 3: decisions already taken

- The computer calls the server, never the other way round. No ports are opened on the computers.
- The server only says "this is for that target". What the target runs, and with which instructions, is written on the computer.
- It is the same program and the same file format. With one computer, no server is needed.

## Phase 4

The design is in [actions.md](actions.md).

## Not planned

A web panel, a hosted service, several organisations, a plugin system, a catalogue of connectors, a rules language, workflows with steps, and Windows.

Services that must be polled or need a login are the job of separate programs that send events to Hermod.
