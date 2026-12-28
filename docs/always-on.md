# Keep Hermod running

`hermod up` stops when you close its terminal. This guide hands it to the system instead: `launchd` on [macOS](#macos), `systemd` on [Linux](#linux). The system starts it when you log in, and again if it dies.

First make it work in a terminal, as the [README](../README.md) explains. Then stop that `hermod up` with Ctrl-C: only one can run with each folder.

## Install the program

The service needs the program in a fixed place. From the folder where you [downloaded or built](../README.md#install) `hermod`:

```sh
mkdir -p ~/.local/bin
install -m 755 hermod ~/.local/bin/hermod
```

If `~/.local/bin` is not in the `PATH` of your terminal, write `~/.local/bin/hermod` where a message of Hermod says `hermod`.

The guide assumes that your configuration is in `~/.hermod`. If it is not, change that folder in the file of the service and in the commands.

## macOS

Run this in a terminal on the Mac itself, with your session open, not through SSH. It writes a file with your real home folder in it, because `launchd` understands neither `~` nor `$HOME`.

```sh
mkdir -p ~/Library/LaunchAgents
cat > ~/Library/LaunchAgents/local.hermod.plist <<END
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key> <string>local.hermod</string>
  <key>ProgramArguments</key>
  <array> <string>$HOME/.local/bin/hermod</string> <string>up</string> </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HERMOD_DIR</key> <string>$HOME/.hermod</string>
    <key>PATH</key> <string>$HOME/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
  </dict>
  <key>KeepAlive</key> <true/>
  <key>ExitTimeOut</key> <integer>60</integer>
  <key>StandardOutPath</key> <string>$HOME/.hermod/hermod.log</string>
  <key>StandardErrorPath</key> <string>$HOME/.hermod/hermod.log</string>
</dict>
</plist>
END
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/local.hermod.plist
```

macOS may tell you that a background item was added. If you turn it off in System Settings, Hermod does not start.

## Linux

For distributions with `systemd`. Run everything as your own user, without `sudo`.

```sh
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/hermod.service <<'END'
[Unit]
Description=Hermod, events for your agents

[Service]
ExecStart=%h/.local/bin/hermod up
Environment=HERMOD_DIR=%h/.hermod
Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin
Restart=always
RestartSec=10
KillMode=mixed
TimeoutStopSec=31min

[Install]
WantedBy=default.target
END
systemctl --user daemon-reload
systemctl --user enable --now hermod
```

`%h` is your home folder: leave it as it is. A user service normally ends when you log out. To start it with the computer and keep it without a session, turn on *linger*:

```sh
loginctl enable-linger
```

`loginctl show-user "$(id -un)" --property=Linger` must then say `Linger=yes`. If it is refused, an administrator has to run `sudo loginctl enable-linger <your user>`.

## Check that it works

```sh
~/.local/bin/hermod test hello
~/.local/bin/hermod events
```

The event must be `delivered`. If there is no answer, Hermod may still be starting: wait a few seconds and try again.

Your own targets may work in your terminal and fail here. `hermod doctor` in your terminal cannot tell, because it looks with the `PATH` of your terminal. So let the service run `doctor`. Add this once:

```sh
cat >> ~/.hermod/config.toml <<'END'

[[rule]]
source = "hello"
types  = ["service-check"]
to     = ["service-check"]

[target.service-check]
kind    = "program"
command = ["hermod", "doctor"]
input   = "json"
END
```

[Restart](#restart-after-changing-the-configuration), and send the event:

```sh
~/.local/bin/hermod test hello --type service-check
```

The answer of `doctor` is in [the log](#the-log). If it finds a problem, the event is `rejected` for `service-check`.

`doctor` only checks that each command, each `only_if`, their folder and the `alert` are there. It does not start them, so it cannot see that `node` is missing, or that an agent has not logged in. For that, send a real test event to each target, and look at the result with `~/.local/bin/hermod show <event>` and at the log.

## Get an alert

Nobody is looking at the log now, so set an [`alert`](../README.md#get-an-alert): a program of yours that runs when a delivery ends `uncertain`, `rejected` or `expired`. An event cut off when the computer turned off is told at the next start.

Try it from the service, with the event that the README gives, because your alert also finds only the programs in the `PATH` of the service. If nothing comes, look in the log for `the alert failed`. Hermod tries a failed alert again by itself, so one that fails because there is no network yet comes later. On Linux, a notification needs your desktop session. If you use Hermod without one, with linger, let the alert send you a message instead.

## The log

- On macOS: `tail -f ~/.hermod/hermod.log`
- On Linux: `journalctl --user -u hermod -f`

If it shows nothing, ask the system whether Hermod is running: `launchctl print gui/$(id -u)/local.hermod` or `systemctl --user status hermod`. On Linux, you may need `sudo journalctl _SYSTEMD_USER_UNIT=hermod.service -f`.

**What it contains.** The number, source and type of each event, and everything that your targets, each `only_if` and your `alert` print: the answers of an agent, and the content of an event if a program prints it, as `printer` in the example does. Hermod deletes the content of old events from its database, but not from the log. Read it before you share it. On macOS, only the permissions of `~/.hermod` protect it: do not open that folder to other users.

**It grows.** On Linux, the journal of the system deletes the oldest part when it reaches its own limit. On macOS nobody does. You can empty it while Hermod runs, with `: > ~/.hermod/hermod.log`.

## Restart after changing the configuration

First look for mistakes. With one, Hermod would not start again, and would receive nothing until you correct it:

```sh
~/.local/bin/hermod doctor
```

It must say `ok` for the `configuration`. It also says that the configuration has changed since Hermod started, until you restart it:

- On macOS: `launchctl kill TERM gui/$(id -u)/local.hermod`
- On Linux: `systemctl --user restart hermod`

Hermod ends what it is delivering, stops, and starts again. On macOS, that can take about 10 seconds more. If it cannot start, the log says why, and the system tries again every 10 seconds.

## Stop and start

To stop on Linux, `systemctl --user stop hermod`. On macOS, the second line waits until it has really stopped:

```sh
launchctl bootout gui/$(id -u)/local.hermod
while launchctl print gui/$(id -u)/local.hermod >/dev/null 2>&1; do sleep 1; done
```

This gives a delivery under way [60 seconds at most](#when-it-stops-in-the-middle-of-a-delivery) on macOS.

To start again:

- On macOS: `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/local.hermod.plist`
- On Linux: `systemctl --user start hermod`

On macOS, `Bootstrap failed: 5: Input/output error` usually means that Hermod is already loaded, or still stopping.

If you change the file of the service, stop and start: on macOS, a restart does not read it again. On Linux, run `systemctl --user daemon-reload` in between.

## What is different from your terminal

The service does not read `.zshrc`, `.bashrc` or `.profile`. So a target that works in your terminal can fail here.

**`PATH`.** Hermod looks for `claude`, `orca` or `node` only in the folders of `PATH` in the file of the service. Your terminal says where each one is with `command -v claude orca node`. If a folder is not in that `PATH`, add it. With `nvm`, that folder changes with each version of Node. You can also write the full path in `command`, or in `orca_command`, but that is not enough for a program that needs another one, such as a script that needs `node`. The two failures look different:

| What is missing | What happens to the event |
|---|---|
| The command itself | It is `waiting`, with `executable file not found in $PATH`. It is delivered once you fix it |
| Something that the command needs, such as `node` | Usually `rejected`, with `exit code 127`. Fix it, and repeat it with `hermod replay <event>` |
| Either of them, for an `only_if` | It is `waiting`, and `hermod show <event>` says why. It goes on once you fix it |

**The folder.** A target without `dir`, and its `only_if`, start in `/` on macOS, and in your home folder on Linux. For an agent, the folder can decide which instructions and permissions it loads, so set `dir` in each one. On macOS, avoid `Documents`, `Desktop` and `Downloads`: the system may block access to them or ask you for permission.

**Variables.** What you `export` in your terminal does not arrive, such as an API key or a proxy. Hermod does not need any: it reads its own secrets only from files. If an agent needs one, the safest way is that `command` runs a small script of yours that reads the key from a file only you can read. You can also add it to the file of the service, but then every target gets it and that file holds a secret: run `chmod 600` on it.

## When it stops in the middle of a delivery

When the system asks Hermod to stop, it stops receiving at once, starts nothing new, and waits for the deliveries under way. Each one can last as long as the `timeout` of its target: 30 minutes, unless you change it. An `only_if` is interrupted at once, and runs again at the next start. **Until it starts again, it receives nothing.** So restart when nothing is being delivered. `~/.local/bin/hermod events --state sending` shows what is.

If the system loses patience first, it kills Hermod. The event is then `uncertain`, and Hermod does not repeat it by itself.

- **On Linux**, `TimeoutStopSec=31min` covers the default `timeout`. If you set a longer one, raise it too. When the computer turns off, the system may wait less: `systemd` 252, for example, gives all your services two minutes. `KillMode=mixed` matters: without it, `systemd` would also stop your agents at once. Even so, when Hermod stops, `systemd` kills whatever a program left running in the background, also if its event is `delivered`.
- **On macOS**, `launchctl kill TERM` waits as long as needed. `launchctl bootout` does not: macOS 27 cuts a larger `ExitTimeOut` down to 60 seconds. After that, the program of the target may go on by itself for a while.

If you do not want to wait, ask Hermod to stop a second time. It interrupts the deliveries, which are then `uncertain`:

- On macOS: `launchctl kill TERM gui/$(id -u)/local.hermod`
- On Linux: `kill -TERM "$(systemctl --user show -p MainPID --value hermod)"`

## Update the program

Note the version you have now, in case you want to go back:

```sh
~/.local/bin/hermod version
```

Then [download or build](../README.md#install) the new one, and stay in its folder.

[Stop the service](#stop-and-start). Then copy your folder and install:

```sh
cp -Rp ~/.hermod ~/.hermod-before-$(date +%Y%m%d-%H%M%S)
install -m 755 hermod ~/.local/bin/hermod
```

Start the service. The copy has your secrets and events too: delete it when you no longer need it.

### Go back

Stop the service, download or build the earlier version, and install it. Do not copy anything back yet: run `~/.local/bin/hermod doctor`. It also says that nothing is receiving, which is normal while the service is stopped.

- **If it says `unknown setting`**, the earlier version does not know that setting. Remove it from the configuration, and run `doctor` again. Before you start, make sure that the target still does its job without it: Hermod would say `delivered` all the same. If it does not, do not go back to that version, or remove the whole target as well as its name in the rules: while the target is there, it still gets the events that were waiting. Without `only_if`, a target gets every event. Without `alert`, nobody tells you about a failure.
- **If it says `made by a newer Hermod`**, and only then, put the copy back, with its own date:

  ```sh
  mv ~/.hermod ~/.hermod-newer
  cp -Rp ~/.hermod-before-20260131-093000 ~/.hermod
  ```

  **Hermod then forgets every event received after the copy, and may deliver again what was waiting in it, even if it was delivered later.** It does not warn you. Only the newer version can open `~/.hermod-newer`, to see what happened since.

Then start the service.

## What it cannot do

- **Start before you log in, on macOS.** After a restart, nothing is received until you log in. On Linux, linger solves it.
- **Receive while the computer is asleep or off.** Then you depend on the service that sends: many try again for some time, but others do not. GitHub, for example, does not repeat a failed delivery by itself.
- **Tell you that Hermod itself is not running.** An [alert](#get-an-alert) needs it alive. Run `~/.local/bin/hermod doctor` from time to time.

## Remove it

On macOS:

```sh
launchctl bootout gui/$(id -u)/local.hermod
rm ~/Library/LaunchAgents/local.hermod.plist
```

On Linux, and `loginctl disable-linger` too if nothing else of yours needs it:

```sh
systemctl --user disable --now hermod
rm ~/.config/systemd/user/hermod.service
systemctl --user daemon-reload
```

Your configuration, secrets, events and the log of macOS stay in `~/.hermod`, and the program in `~/.local/bin`.
