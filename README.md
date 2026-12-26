<h1 align="center">m3llo</h1>

<p align="center">
  <strong>Voice, streaming, and proof last night's clutch actually happened.</strong>
</p>

<p align="center">
  <a href="https://m3llo.app">m3llo.app</a> &nbsp;·&nbsp;
  <a href="https://m3llo.app/vs/">Compare</a> &nbsp;·&nbsp;
  <a href="#download">Download</a> &nbsp;·&nbsp;
  <a href="#for-developers">For developers</a> &nbsp;·&nbsp;
  <a href="#self-hosting">Self-hosting</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/platform-windows%20%7C%20macos%20%7C%20linux-blue" alt="Platform: Windows, macOS, Linux" />
  <img src="https://img.shields.io/badge/license-Apache%202.0-green" alt="License: Apache 2.0" />
  <img src="https://img.shields.io/github/stars/mollohq/m3llo?style=flat&color=EB4D5F" alt="GitHub stars" />
</p>

---

<p align="center">
  <img src=".github/assets/readme-hero.png" alt="m3llo showing the crew feed with a session replay, a weekly recap, voice clips, and crew chat" width="100%" />
</p>

## What is m3llo

m3llo is the app for your gaming crew. Voice and streams while you play, a clip button for the plays worth keeping, and a crew feed that holds on to all of it: the session, the clips, who showed up, who carried, and a weekly recap of how it went.

Built for the people you actually play with. Five of you, or fifty, who know each other by name. If you run a big community on Discord, this is not for you.

- **Voice** that stays out of the way. Low latency, neural noise cancellation.
- **Stream** your screen at 1080p60. Hardware encoded on your GPU, your CPU stays with your game.
- **Chat** with markdown, replies, reactions, GIFs.
- **Crew feed** with clips, sessions, and a weekly recap. Come back tomorrow, the crew is still there.

For the longer version see **[m3llo.app](https://m3llo.app)** or the **[honest comparison](https://m3llo.app/vs/)** against Discord, TeamSpeak, Guilded, and Medal.

Made in Europe.

---

## Download

Grab the latest build for your platform:

<p align="center">
  <a href="https://m3llo.app/get/windows?ref=readme">
    <img src="https://img.shields.io/badge/Download-Windows-0078D6?style=for-the-badge&logo=windows&logoColor=white" alt="Download for Windows" />
  </a>
  &nbsp;
  <a href="https://m3llo.app/get/macos?ref=readme">
    <img src="https://img.shields.io/badge/Download-macOS-000000?style=for-the-badge&logo=apple&logoColor=white" alt="Download for macOS" />
  </a>
  &nbsp;
  <a href="https://m3llo.app/get/linux?ref=readme">
    <img src="https://img.shields.io/badge/Download-Linux-FCC624?style=for-the-badge&logo=linux&logoColor=black" alt="Download for Linux" />
  </a>
</p>

All releases, changelogs, and previous versions on the [Releases page](https://github.com/mollohq/m3llo/releases).

---

## Community

We hang out on m3llo itself.

- **m3llo crew:** [m3llo.app/join/LAWK-N24N](https://m3llo.app/join/LAWK-N24N)
- **Bluesky:** [@m3llo.app](https://bsky.app/profile/m3llo.app)
- **Reddit:** [r/m3llo_app](https://reddit.com/r/m3llo_app)
- **Threads:** [@m3llo.app](https://www.threads.com/@m3llo.app)
- **Issues:** [GitHub Issues](https://github.com/mollohq/m3llo/issues) for bugs and feature requests

---

# For developers

The rest of this README is for people who want to read the code, build m3llo from source, or run their own instance.

## Guiding principles

- **Performance is the feature.** Targets: `<100MB install` · `<80MB RAM in active voice` · `1080p60 stream` · `<60ms WAN latency`
- **Self-hostable.** The client and backend are open source, and the SFU is source available. Run your own instance with no dependency on our infrastructure.
- **Your own SFU.** Voice and streams run through [m3llo-sfu](https://github.com/mollohq/m3llo-sfu). We run it in the EU for m3llo.app. Self-hosters run their own.
- **UX matters as much as code.** Follow the design system in [`designs/design-system.html`](designs/design-system.html).

## Build from source

Building and running is supported on Windows, macOS and Linux.

**Prerequisites:**

- Rust 1.75+
- CMake 3.20+
- Visual Studio 2022 (Windows) with C++ workload, or Xcode (macOS)
- Docker (for backend)

```bash
# Clone
git clone https://github.com/mollohq/m3llo.git
cd mello

# Start backend
cd backend && docker compose up -d

# Run client
cd .. && cargo run -p mello-client
```

Nakama console at `http://localhost:7351` (admin / adminadmin)

Full setup and platform-specific notes in [`specs/05-GETTING-STARTED.md`](./specs/05-GETTING-STARTED.md).

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                         CLIENT                              │
│                                                             │
│   ┌───────────┐    ┌─────────────┐    ┌──────────────┐      │
│   │  Slint UI │    │ mello-core  │    │  libmello    │      │
│   │  (Rust)   │◄──►│  (Rust)     │◄──►│  (C++)       │      │
│   │           │    │             │    │              │      │
│   │  Native   │    │  App logic  │    │  Voice       │      │
│   │  UI       │    │  Nakama     │    │  Stream      │      │
│   │           │    │  client     │    │  Transport   │      │
│   └───────────┘    └─────────────┘    └──────────────┘      │
└─────────────────────────────────────────────────────────────┘
                              │
                              ▼
┌─────────────────────────────────────────────────────────────┐
│                         BACKEND                             │
│          Nakama (Auth, Chat, Presence, SFU tokens)          │
│                        PostgreSQL                           │
└─────────────────────────────────────────────────────────────┘
```

Deep dives live in [`/specs`](./specs). Start with [`00-ARCHITECTURE.md`](./specs/00-ARCHITECTURE.md), then the pipeline specs for voice, video, streaming, and networking.

### Stack

| Component | Technology | Notes |
|-----------|------------|-------|
| UI | [Slint](https://slint.dev) | Rust-native |
| Client logic | Rust | mello-core |
| Media layer | C++ | libmello |
| Transport | [libdatachannel](https://github.com/paullouisageneau/libdatachannel) | WebRTC to the SFU |
| Audio codec | Opus | BSD licensed |
| Noise suppression | RNNoise | BSD licensed |
| Echo cancellation | WebRTC AEC3 + AGC2 | BSD licensed |
| Voice activity | Silero VAD | MIT licensed |
| Video decode | OpenH264 + dav1d | BSD licensed, no GPL |
| Backend | [Nakama](https://heroiclabs.com/nakama/) + PostgreSQL | Apache 2.0 |

## Contributing

**Open source, code by invitation.** The code is public under Apache 2.0. Read it, fork it, run your own instance. Pull requests are open to collaborators only.

We are a very small team. A clear no up front beats a pull request that waits for weeks.

This is what helps us most:

- **Bugs:** open an [issue](https://github.com/mollohq/m3llo/issues). Tell us your platform, your version, and the steps that show the bug.
- **Ideas:** open an [issue](https://github.com/mollohq/m3llo/issues), or tell us in the [m3llo crew](https://m3llo.app/join/LAWK-N24N).
- **Translations:** suggest and vote on [i18n.m3llo.app](https://i18n.m3llo.app). You need a m3llo account, not a pull request. The glossary and the style rules are in [TRANSLATING.md](./TRANSLATING.md).
- **Self-hosting:** tell us what broke, or what the docs miss.
- **Code:** start with an issue. If we want help with a change, we invite you.

To see how we work, read [CLAUDE.md](./CLAUDE.md) and [`/specs`](./specs). If you run a fork, `./scripts/check.sh` is the gate that we run on every change.

---

## Self-hosting

The client and backend are open source, and the SFU is source available. For those of you who never really got over losing Ventrilo. For the tinkerers who need another project for that dusty Raspberry Pi in the drawer. We're one of you ourselves.

Full setup instructions in [/docs/self-hosting.md](./docs/self-hosting.md).

### Self-hosted vs m3llo.app

|   | Self-hosted | m3llo.app |
|---|---|---|
| Voice and streams | Your own SFU | Hosted SFU in the EU |
| All other features | Identical | Identical |
| Your data | Stays on your hardware | EU-based, GDPR |
| Setup | Your own hardware | Zero setup |
| Cost | Free | Free, optional add-ons |

Same client, same features. The difference is who runs the backend and the SFU.

---

## License

Apache 2.0. See [LICENSE](LICENSE). The SFU in [m3llo-sfu](https://github.com/mollohq/m3llo-sfu) uses FSL-1.1-ALv2: each release becomes Apache 2.0 two years after it ships.

The notification sounds in `mello-core/assets/sounds` are by Petter B. and are not under Apache 2.0. See their [LICENSE](mello-core/assets/sounds/LICENSE).

---

<p align="center">
  <a href="https://github.com/mollohq">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/assets/mollo-tech-white.png">
      <source media="(prefers-color-scheme: light)" srcset=".github/assets/mollo-tech-black.png">
      <img src=".github/assets/mollo-tech-white.png" alt="Mollo Tech AB" height="48">
    </picture>
  </a>
  <br/>
  <sub>Made in Göteborg, Sweden by <a href="https://github.com/mollohq">Mollo Tech AB</a></sub>
</p>
