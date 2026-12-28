# How to release

For the maintainer. A tag builds everything and leaves a **draft**, which only those who can write in the repository see until you publish it by hand. The tag itself is not a draft: in a public repository, everybody sees it at once, and `go install` can use it.

## Which number

Versions follow [Semantic Versioning](https://semver.org). While they start with 0, the configuration may change: raise the second number if an owner has to change something or the database gets a new format (0.1.0 to 0.2.0), and the third for the rest (0.1.0 to 0.1.1).

## Once, before the first version

- **Decide who can put a tag.** Whoever puts a tag `v…` chooses the code that is built. On GitHub, in **Settings**, **Rules**, **Rulesets**, make one for tags with the pattern `v*` that restricts creating, updating and deleting them, and let only yourself bypass it. In a private repository, that may need a paid plan.
- **Make the repository public** before you publish the draft. In a private one, nobody else can download the files, and the addresses of the README do not work. You can put the first tag while it is still private: then a mistake can be corrected with the same number.

## Steps

1. In a pull request, write the date in `CHANGELOG.md`: `## 0.1.0 - <year>-<month>-<day>`. For later versions, first move there what is under `Unreleased`. Without that line and its date, the release fails.
2. Merge it, and wait until the checks on `main` pass.
3. Put the tag on that commit, and push only the tag:

   ```sh
   git switch main
   git pull
   git tag v0.1.0
   git push origin v0.1.0
   ```

4. Wait for the `release` workflow. It runs all the tests again, builds the four programs, checks that each one says it is that version, and creates the draft.
5. Look at the draft, in **Releases**. Its title must be `Hermod v0.1.0`. If it says `INCOMPLETE`, something was cut off: do not publish it. It must have four `.tar.gz` files, `SHA256SUMS` and the notes. Download the one for your computer, check its sum, and try it.
6. Publish it: **Edit**, and then **Publish release**. Leave it as the latest one and not as a pre-release, because the README downloads the latest.
7. Follow the download steps of the README once, without being logged in to GitHub.
8. Update `docs/roadmap.md`, if it still says that this version has to be published.

## If something fails

The release has not been published yet, so you can start again. If there is a draft, delete it: the workflow refuses to make a second one.

- **A failure that was not in the code**, such as the network: run the workflow again from GitHub.
- **Something to correct:** correct it in `main`. If the repository is private, or nobody can have used the tag, delete it with `git push origin :refs/tags/v0.1.0` and `git tag -d v0.1.0`, and tag the new commit. If the repository is public, use the next number instead: Go keeps for ever the first code it downloads for each tag.

## Notices collected by hand

`scripts/licenses.sh` copies the licence files of each dependency. `modernc.org/libc` is made from the C code of musl, and leaves out the notices that some files of musl have. They are in `scripts/notices`, in a file with the version of the module. When that version changes, the check fails until you look at them again:

1. The `Makefile` of the new version of `modernc.org/libc` says which commit of musl it uses. If it is the same as in the file of notices, and the first line of its `ccgo_linux_*.go` and `musl_darwin_*.go` names the same files, the notices are the same.
2. If not, look in those files of musl for comments with a copyright, and correct the file of notices. Look at `int128.go` too.
3. Give the file the new version as its name, and run `sh scripts/licenses.sh`.

## Try it without a tag

`sh scripts/build.sh` builds the same files in `dist`, and `sh scripts/notes.sh v0.1.0` prints the notes, once `CHANGELOG.md` has the date of that version. Neither of them publishes anything. Only a real tag tries the `release` workflow itself.
