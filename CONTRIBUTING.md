# Contributing

Thank you for looking. Hermod is young and has one maintainer, so small and clear changes are the easiest to accept.

**Found a security problem?** Do not open an issue with the details. See [SECURITY.md](SECURITY.md).

## Before you write code

- **A bug, or a mistake in the documents:** open an issue, or go straight to a pull request if the fix is small.
- **Something new:** open an issue first. Say what you need to do, not only the setting you would add. Hermod stays small on purpose: [AGENTS.md](AGENTS.md) says what it is not, and what is not accepted.

## Making the change

1. Read [AGENTS.md](AGENTS.md). It has the promises that must hold, the map of the code, the commands and the style. It is for people as much as for agents.
2. Work in a branch, one subject for each pull request.
3. Run these on your computer:

   ```sh
   gofmt -l .
   go vet ./...
   go vet -tags crashtest ./...
   go test -race ./...
   go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
   go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
   sh scripts/licenses.sh --check
   sh scripts/build.sh
   ```

   `gofmt` must print nothing. GitHub Actions runs all these checks on Linux and macOS for each pull request and push to `main`. `licenses.sh` fails if `THIRD_PARTY_LICENSES.txt` does not match the dependencies: run it without `--check`, and read what changes. `build.sh` leaves in `dist` the files of a release. The two `go run` commands download the tools on first use. `govulncheck` also needs access to the Go vulnerability database.

   The tests take about a minute. They need Go and, for `-race`, a C compiler (on macOS, the command line tools of Xcode).
4. Say in the pull request what you checked and what you could not.

You may use an agent to write code. You answer for the result: read it, understand it and test it.

## Privacy

Treat issues and pull requests as public, whoever can see them today. Before pasting a log, a configuration or an event, remove names, addresses, identifiers and secrets. Your commits also carry your name and email.

## Licence

Contributions are accepted under the [Apache License 2.0](LICENSE), the licence of the project. There is nothing to sign.
