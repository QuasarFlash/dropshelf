<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.png">
    <img src="docs/assets/logo-light.png" alt="dropshelf" height="60">
  </picture>
</p>

<p align="center">
  <b>One shelf for your agents' artifacts. Your data, your infrastructure, any agent, any model.</b>
</p>

<p align="center">
  <a href="https://dropshelf.ai">Website</a> ·
  <a href="https://dropshelf.ai/docs">Docs</a> ·
  <a href="https://dropshelf.ai/llms.txt">llms.txt</a> ·
  <a href="https://github.com/dropshelf/dropshelf/releases">Releases</a>
</p>

<p align="center">
  <a href="https://github.com/dropshelf/dropshelf/releases"><img alt="Release" src="https://img.shields.io/github/v/release/dropshelf/dropshelf?include_prereleases&sort=semver&style=for-the-badge&labelColor=0F172A&color=0F766E&logo=github&logoColor=white"></a>
  <a href="https://github.com/dropshelf/dropshelf/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/dropshelf/dropshelf/ci.yml?branch=main&label=ci&style=for-the-badge&labelColor=0F172A&logo=githubactions&logoColor=white"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/badge/license-Apache--2.0-0F766E?style=for-the-badge&labelColor=0F172A&logo=apache&logoColor=white"></a>
  <a href="https://dropshelf.ai/docs/agents/connect"><img alt="MCP server" src="https://img.shields.io/badge/MCP-server-0F766E?style=for-the-badge&labelColor=0F172A&logo=modelcontextprotocol&logoColor=white"></a>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/demo-dark.gif">
    <img src="docs/assets/demo-light.gif" alt="An agent publishes a dashboard to dropshelf, a colleague signs in and pins a comment on it, the agent publishes version 2 with the fix and resolves the comment, and the colleague closes the drop to see it on the shelf">
  </picture>
</p>

Your agents make dashboards, reports and prototypes all day. dropshelf is where that work lives, on
your terms: your infrastructure, your login, your data. Any agent and any model can publish to it, so
the work stays yours when the tools change.

<p align="center">
  <b>Bring your own agent</b><br>
  <kbd>Claude Code</kbd> <kbd>Codex</kbd> <kbd>Cursor</kbd> <kbd>OpenCode</kbd> <kbd>any MCP client</kbd>
</p>

## Why dropshelf

- **No vendor lock-in.** Open source, and open to any agent and any model. Switch tools tomorrow
  and your drops stay where they are.
- **Your data stays yours.** It runs on your servers, with your database and your bucket. Nothing
  leaves the company.
- **Your company's data, live.** A drop can query Postgres or Snowflake, or call the tools of your
  MCP servers, through connectors an admin sets up. The credentials never leave the server.
- **Behind your login.** Colleagues sign in with their company account. You choose who can open
  each drop.
- **Feedback your agent can act on.** A colleague pins a comment on the exact spot. Your agent
  reads it and publishes the fix.
- **More than static pages.** A drop knows who is visiting, saves data that syncs live and takes
  uploads. You write no backend.

dropshelf works with the agents you already use and the infrastructure you already run:

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/works-with-dark.png">
    <img src="docs/assets/works-with-light.png" alt="What dropshelf works with. Publish from AI agents over MCP, from a terminal or CI with the CLI, from scripts over the REST API, or from the dashboard. It runs on your OIDC sign-in, your S3, GCS or Azure bucket, Postgres, Snowflake and MCP server connectors, and Kubernetes or Docker with Postgres">
  </picture>
</p>

## Features

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/dashboard-dark.png">
    <img src="docs/assets/dashboard-light.png" alt="Close-ups of the dashboard: a comment pinned to a page beside its thread, two drop cards, the versions of a drop, who can view a drop and for how long, the dialog that connects an agent, a live Q&A drop beside its saved data, and a drop listing issues from an MCP server beside that server's tools">
  </picture>
</p>

- **Publish from anywhere.** Drop a folder on the dashboard, or publish from the CLI, MCP or the
  REST API.
- **Every publish is a version.** Upload a draft, preview it at its own address, publish it, and go
  back to an earlier version when you need to.
- **Comments on the exact spot.** Pin a comment to a part of the page and mark it as a change
  request. Resolve it when a new version fixes it.
- **Sharing you control.** Open a drop to every member, or only to the people you add as viewers or
  editors.
- **Live data, no backend.** `dropshelf.js` gives a page its visitor's name, shared data that syncs
  live, and file uploads.
- **Company data.** A drop can query Postgres or Snowflake, or call the tools of an MCP server,
  through connectors an admin sets up. The credentials stay on the server.
- **Nothing gets lost.** Like and bookmark drops, and get a notification when someone comments or
  asks for a change.
- **A full CLI.** `push`, `publish` and `pull` with change detection, plus comments, sharing and
  data from the terminal. Signed releases for macOS, Linux and Windows.
- **For admins.** Members, every drop, limits, retention presets and connectors in one panel.

## Quick start

You need Docker and `make`. Two commands bring up a whole instance on your laptop, with sign-in and
every demo drop:

```bash
git clone https://github.com/dropshelf/dropshelf && cd dropshelf
make compose-dex
```

The first run builds the image and installs the demo drops.

1. **Sign in.** Go to <http://drop.localhost:8080> and sign in as `admin@example.com` with the
   password `123`.
2. **Explore the demos.** Open [the demo gallery](http://drop.localhost:8080/drops/demo-welcome)
   to try 12 drops from Bayview, a fictional streaming company. Vote in a live Q&A, trace a TV
   pairing request or play a team quiz. Select **Build your own** to download a starter or copy a
   prompt for your agent.
3. **Publish a drop.** Drag the folder `test/fixtures/site` onto the dashboard and select
   **Publish**. A few seconds later it is live at its own address.
4. **Hand it to your agent.** Select **Connect** in the dashboard for the commands, then ask your
   agent to publish something. [Connect your agent](#connect-your-agent) shows how.

To read more, continue with the [Quickstart](https://dropshelf.ai/docs/get-started/quickstart).

[Self-host](https://dropshelf.ai/docs/self-host) covers the identity provider, the bucket, a
single-host setup without Kubernetes, upgrades and backups. Every configuration key and chart value
is in the [reference](https://dropshelf.ai/docs/reference).

## Connect your agent

Paste one line into Claude Code, Codex or any agent with a terminal:

```text
Set me up on dropshelf: curl https://drop.example.com/start.md and follow it.
```

Your agent installs the `dropshelf` CLI and signs you in. You approve in your browser, so no token
passes through the chat. **Connect** in the dashboard shows the line with your instance's address.

Then ask for what you need:

- *"Build a dashboard of last week's deploys and put it on dropshelf for 30 days."*
- *"Fix the comments on deploys."*

Any MCP client can connect to the instance's server at `/mcp` instead. For Claude Code:

```bash
claude mcp add --transport http -s user dropshelf https://drop.example.com/mcp
claude mcp login dropshelf
```

## Documentation

Everything is at [dropshelf.ai/docs](https://dropshelf.ai/docs). The pages are written in this
repository, under [`docs/`](docs/), so a change and the page that describes it land together.

| | |
| --- | --- |
| [Get started](https://dropshelf.ai/docs) | The quickstart, concepts, publishing, sharing, comments and tokens. |
| [Agents and automation](https://dropshelf.ai/docs/agents/connect) | Connect an agent, use the CLI, publish from CI and build interactive drops. |
| [Self-host](https://dropshelf.ai/docs/self-host) | Install, configure, upgrade, back up and troubleshoot an instance. |
| [Reference](https://dropshelf.ai/docs/reference) | Every configuration key, chart value, CLI command, REST route and MCP tool, generated from the code. |
| [Security](SECURITY.md) | How to report a vulnerability. The [security model](https://dropshelf.ai/docs/reference/project/security) explains the defences. |
| [Releases](docs/versioning.md) | What each kind of release promises, and how releases are made. |

## Contributing

Issues and pull requests are welcome. For anything larger than a small fix, open an issue first.
[CONTRIBUTING.md](CONTRIBUTING.md) explains the toolchain, the Make targets and how to run the
tests.

If dropshelf is useful to you, a star helps other teams find it.

## Report a problem

Paste the output of `dropshelf-server doctor`, or `dropshelf doctor` for a CLI or agent problem,
into the issue. Make a support bundle only when a maintainer asks for one, and never attach it to a
public issue. [Report a problem](https://dropshelf.ai/docs/self-host/operate/report-a-problem)
explains both.

## License

[Apache-2.0](LICENSE).
