# Self-hosting

The client and the backend are open source, and the SFU is source available. If you run them yourself, your data stays on your hardware.

## Backend

`backend/docker-compose.yml` starts PostgreSQL 15, Nakama 3.43.1 with the m3llo Go modules, and an S3-compatible store (RustFS) for clips, snapshots, chat media and diagnostics.

```bash
cd backend && docker compose up -d
```

The Nakama console is at `http://localhost:7351`. The login is in `backend/nakama/data/local.yml`.

The backend creates its own tables for the crew ledger at start. If you use your own PostgreSQL, the Nakama database user must be allowed to create tables and indexes. The bundled compose setup needs nothing.

## SFU

Voice and streams run through the SFU. Run [m3llo-sfu](https://github.com/mollohq/m3llo-sfu) (its `SELF-HOSTING.md` covers the SFU side), then point Nakama at it. `backend/docker-compose.yml` passes these variables to Nakama:

- `SFU_REGIONS`: your SFUs as `region=endpoint`, comma-separated. One SFU: `SFU_REGIONS=eu-west=wss://sfu.example.com:8443/ws`. Each region name must match the `SFU_REGION` of that SFU. With several regions, the client measures each one and joins the nearest.
- `SFU_JWT_PRIVATE_KEY`: the RS256 private key Nakama uses to sign short-lived SFU tokens. The SFU gets the public key.
- Optional: `SFU_DEFAULT_REGION` (else the first region) and `SFU_HEALTH_PORT` (else 8080, the SFU's `/health` port).

Nothing is built in. Without a key or a region, joining a voice channel and starting a stream fail with `SFU_UNAVAILABLE`, and the Nakama start log says why. `backend/.env.example` lists all SFU variables.

## Client
Build from source, see [`specs/05-GETTING-STARTED.md`](../specs/05-GETTING-STARTED.md). To point the client at your backend, set `NAKAMA_HOST`, `NAKAMA_PORT`, `NAKAMA_SSL`, `NAKAMA_SERVER_KEY` and `NAKAMA_HTTP_KEY`. The server key must match the one your Nakama uses. See `mello-core/src/config.rs`.

## Sign-in
A social sign-in provider turns on only when its client ID is set in the backend environment. The IDs are listed in `backend/.env.example`. Without them, sign-in is email and password. The backend takes a Google or Apple sign-in only for the client IDs you set there. If you build the iOS app, add its IDs as `GOOGLE_EXTRA_CLIENT_IDS` and `APPLE_EXTRA_CLIENT_IDS`.

## Service events
The backend can send small events about itself to a receiver of your own, for example that it started or refused a call. It is off by default, and nothing goes to us. Set `MELLO_EVENTS_URL` and `MELLO_EVENTS_KEY` in `backend/.env` to turn it on. The format is in [`specs/04-BACKEND.md`](../specs/04-BACKEND.md) section 11.1.

Your receiver can also answer with an action: ban an account that is less than a day old, or pause new accounts for up to 30 minutes. Both are off until you turn them on with the admin call `admin_account_guard_set`. You can pause new accounts yourself with `admin_new_accounts_pause`. People who have an account sign in as usual during a pause. The admin calls are in section 4.9 of the same spec.

## Before you expose it

The compose file is a development stack. Change these first:

- The development keys: `NAKAMA_HTTP_KEY` and the socket server key in `backend/nakama/data/local.yml`.
- The server secret: set `MELLO_SERVER_RPC_SECRET` in `backend/.env` to a long random value. The admin calls need it. The compose file opens those calls to the HTTP key alone (`MELLO_SERVER_RPC_OPEN=1`), and the HTTP key is in every client build. If you run your own copy of the site or the admin tool, give it the same value.
- The console login in `backend/nakama/data/local.yml`.
- The S3 credentials `minioadmin` / `minioadmin` in the compose file.
- The PostgreSQL password `localdev`.
- The published ports for PostgreSQL (5432) and the S3 store (9000, 9001).
- The dev seed: set `MELLO_ENABLE_DEV_SEED=0` in `backend/.env`. The compose file turns on two development RPCs that rewrite the users and crews with the seed names (`specs/04-BACKEND.md` section 4.7).
