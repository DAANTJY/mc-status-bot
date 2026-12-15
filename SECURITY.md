# Security policy

## Reporting a vulnerability

Please **do not** open a public issue for security problems. Use GitHub's private reporting instead: open the **Security** tab of this repository and choose **Report a vulnerability**.

Include what you found, how to reproduce it and which version or commit you tested. Please allow a reasonable amount of time for a fix before disclosing the issue.

## Supported versions

Only the latest release receives security fixes.

## Scope

MC Status Bot is a read-only monitor. Reports about the following are especially welcome:

- leaking the Discord token, password hashes or other secrets (logs, web pages, API, image layers)
- bypassing dashboard authentication, or any way to change state through the web interface
- escaping Discord Markdown/mentions or HTML from server-provided text (MOTD, player names, version)
- container hardening regressions
