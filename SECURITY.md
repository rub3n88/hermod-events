# Security

## Reporting a problem

Report it privately on GitHub: the **Security** tab of this repository, then **Report a vulnerability**.

If that button is not there, open an issue that only says you have a security report and need a private way to send it. Do not include any detail.

Useful to include: what an attacker could do, the steps to repeat it, what `hermod version` says and your system. Use invented data, never real events or secrets.

There is one maintainer and no promised response time. You will be credited in the notes of the fix, unless you prefer not to be.

## Supported versions

Fixes go to the `main` branch and to the next version. Earlier versions do not get them.

## What counts

For example:

- An event accepted with a wrong signature, or without one where it is required.
- An event that changes its target, the program that runs or the owner's instructions, or that breaks out of the block marked as outside information.
- A secret, or the body of an event, that Hermod itself writes in its log or in an error.
- Files that other users of the computer can read.
- An uncertain delivery that is repeated without a person deciding it.

## What is already known

These are limits of the design, explained in the README, under [Security](README.md#security) and [Rules and targets](README.md#rules-and-targets):

- A model can be deceived by the text of an event, even when it is marked. The permissions of the agent are what protect you.
- Programs that run as the same user can read Hermod's files. Nothing is encrypted at rest.
- Some services do not sign the headers with the type and the identifier.
- A source without a signature accepts anyone who knows its address.
- The log shows the type of each event, which may come from its body.
- What a target prints goes to the same terminal as the log, and may have content.
- The text for an Orca chat travels in the arguments of a command. Other programs on the computer can see it while it runs.
