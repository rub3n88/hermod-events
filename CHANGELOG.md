# Changelog

What changes for someone who uses Hermod. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## Unreleased

Nothing yet.

## 0.1.0 - date to be set

The first version. It works on a single computer. The configuration may still change from one version to the next, and this file will say how.

### Added

- Receive webhooks on this computer, signed with Standard Webhooks or HMAC-SHA256, or unsigned at a secret address.
- Store each new event before confirming it. If a service reuses an identifier with other content, only the first content is kept, with a warning.
- Recognise duplicates for 30 days, if the service gives each event a stable identifier.
- Rules by source, type and fields with an exact value: text, whole numbers, and true or false. Decimals are refused when the configuration is loaded.
- Deliver to any program, or to an existing Orca chat, one event at a time for each target.
- `dir`, the folder where a `program` target starts. If it is missing or cannot be entered, the event waits, and `hermod doctor` says so.
- `input = "json"` for a `program` target: the event as one JSON object, for programs without a model. It does not go with `instructions` or `fields`. The limit is 600 launches per hour, unless you set `max_per_hour`.
- `only_if`, for any target: a program of yours that looks at each event before it is delivered. With exit code 0 it goes on, with 10 it is `skipped`, and with anything else it waits. It does not count for `max_per_hour`. A target without it gets the same events as before, with the same input, order, limit and retries.
- Programs get `HERMOD_DIR`, the absolute path of the folder in use, so that they can run `hermod show`.
- Retries of what certainly did not arrive, and expiry. A delivery that may have arrived is marked as uncertain, and only a person can repeat it.
- `alert`, a program of yours that runs when a delivery ends `uncertain`, `rejected` or `expired`, also after Hermod was cut off. It gets nothing that the sender chose. If it fails, Hermod tries again for 30 days, at most once an hour in the end. `hermod doctor` checks that it exists. The database changes to version 3, so earlier builds refuse to open it. What had failed before gives no alert.
- An hourly limit of launches. What certainly did not start does not count.
- Commands: `init`, `up`, `test`, `events`, `show`, `replay`, `doctor` and `version`. `hermod version` also says the commit, or that it is the one of the tag.
- `hermod test` checks explicit `--type` and `--id` against the event before sending it. If no rule matches the built-in example, it suggests trying `--file` with the fields the rule needs.
- `hermod test` refuses an `--id` or `--type` that starts or ends with a space when it goes in a header, which would lose the space.
- `hermod doctor` and `hermod test` say when the configuration or a secret has changed since `hermod up` started, and ask you to restart it.
- `hermod doctor` warns about HMAC secrets shorter than 24 bytes.
- A guide to [keep Hermod running](https://github.com/rub3n88/hermod-events/blob/main/docs/always-on.md) with `launchd` on macOS and `systemd` on Linux.
- Programs to download for macOS and Linux, on arm64 and amd64, with their SHA-256 sums and the licences of the code they contain. On macOS they have no Apple developer certificate: the README explains what that means.
