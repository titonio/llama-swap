---
title: Docker compose engines
summary: Run a model as a docker compose service instead of a cmd, with llama-swap allocating the host port and docker compose stopping the containers.
category: guides
tags: [docker, compose, container, engine, ports, port, model-runtime, unload, unload-timeout, project-name, vllm]
config_keys: [models.*.compose, models.*.compose.files, models.*.compose.service, models.*.env, models.*.proxy, models.*.cmdStop, unloadTimeout, healthCheckTimeout]
updated: 2026-10-31
---

# Docker compose engines

An engine can be described by a compose project instead of a `cmd`. llama-swap
runs the service attached, so the container's logs land in llama-swap's log, a
container that dies looks like any other upstream that died, and unloading the
model stops the containers.

```yaml
models:
  "qwen3-8b":
    compose:
      files:
        - "./compose/vllm.yml"
      service: vllm
```

Both keys are required. `files` is passed to `docker compose -f` in order, `service`
is the service the engine runs in. They are used verbatim, so a relative path is
relative to the directory llama-swap was started in — use absolute paths if that
is not where your compose file lives. `compose` replaces `cmd`: setting `cmd` or
`cmdStop` next to it is a config error, not a merge.

A fuller example lives in [docs/example-compose.yaml](../../../example-compose.yaml).

## The port is llama-swap's to choose

llama-swap allocates a host port for the model, exactly as it does for `${PORT}`,
and passes it to the compose project as `LLAMA_SWAP_PORT`. The compose file
publishes it:

```yaml
services:
  vllm:
    image: vllm/vllm-openai:latest
    ports:
      - "${LLAMA_SWAP_PORT}:8000"
    command: ["--model", "Qwen/Qwen3-8B"]
```

The default `proxy` then points at `http://localhost:${PORT}` and is already
correct. If you pin `LLAMA_SWAP_PORT` in the model's `env` instead, the port
llama-swap allocated is not the one published, so `proxy` has to name the pinned
one. Writing `${PORT}:8000` in the compose file does not work — that is
compose's own interpolation, and it fails at start because `PORT` is not in the
environment. A compose file can keep its own `ports:` mapping instead; see
below.

## A compose file that publishes its own port

A compose file you do not want to edit can keep a fixed host port. llama-swap
still allocates a port for the model and exports it as `LLAMA_SWAP_PORT`, but
nothing publishes that port, so `proxy` has to name the one the file does
publish:

```yaml
healthCheckTimeout: 3600
unloadTimeout: 150
models:
  halogen:
    compose:
      files: ["/srv/halogen/compose.yaml"]
      service: halogen
    proxy: http://127.0.0.1:8731
```

Here the compose file publishes `"8731:8731"`, so the port llama-swap allocated
is never published and stays unused, and `proxy` names 8731 instead. Only one
model can own a fixed host port: a second one publishing 8731 fails at start
with the port already in use. `healthCheckTimeout` is raised because this
engine downloads its weights on first start — the deadline is not extended by
the pull and download that `docker compose up` streams to the log.

## Stopping, and how long it takes

Unloading sends SIGTERM to the compose process, which stops the containers and
exits. Containers are stopped, never removed, so a model cache on a bind mount
survives. Give the chain room: compose stops each container within its own
`stop_grace_period` (10s by default), and llama-swap sends SIGKILL after
`unloadTimeout` (10s by default). If an engine needs longer to free the GPU,
raise `unloadTimeout` and keep the service's `stop_grace_period` below it:

```yaml
unloadTimeout: 60
models:
  "qwen3-8b":
    compose:
      files: ["/srv/compose/vllm.yml"]
      service: vllm
```

On Windows there is no SIGTERM to forward into compose, so llama-swap stops the
service with `docker compose ... stop <service>` for you.

The one exception is a stop that never finishes: after `unloadTimeout` llama-swap
SIGKILLs the `docker compose` process, and the containers it was in the middle of
stopping stay up. That is the only path where a container outlives its model —
raise `unloadTimeout`, or stop the leftovers by hand.

## One project per model

llama-swap sets `COMPOSE_PROJECT_NAME=llama-swap-<model-id>` for the project, so
two models that share a compose file run as two independent projects and cannot
start or stop each other's containers. A model id compose cannot use is sanitized
and gets a hash suffix (`llama-swap-qwen3-8b-1a2b3c4d`), so the id in the config
is not always the name on the containers; with `logLevel: debug`, the
`Executing start command: … env:` line prints the exact value. Set
`COMPOSE_PROJECT_NAME` in the model's `env` when you want a name of your own — to
drive the same project from the `docker compose` CLI, for instance. Any other
compose variable works the same way:

```yaml
models:
  "qwen3-8b":
    env:
      - "COMPOSE_PROFILES=gpu"
    compose:
      files: ["/srv/compose/vllm.yml"]
      service: vllm
```

## What goes wrong

- **`health check timed out ... check that its ports: mapping publishes
  LLAMA_SWAP_PORT`** — the service is running but nothing is listening on the
  port llama-swap allocated. The `ports:` line is missing, still says `${PORT}`,
  or publishes a different host port — in which case `proxy` has to name that
  port instead.
- **The model is never ready but the container is healthy** — the engine does not
  answer on `/health`, which is what `checkEndpoint` defaults to. Point
  `checkEndpoint` at a route the engine really serves, or set it to `none` if it
  has none.
- **The first load times out on a large image** — `docker compose up` pulls the
  image before the container starts, and the pull streaming into the log does not
  count as progress, so `healthCheckTimeout` bounds it like any other load.
  Pre-pull the image, or raise `healthCheckTimeout`.
- **`docker compose` fails immediately in the log** — the compose file, its
  `env_file`, or the image is wrong. Compose resolves `.env` and the paths inside
  the compose file against the *project* directory, the directory of the first
  `-f` file, not the directory `llama-swap.yaml` lives in. Ask the containers
  themselves with `docker compose -p <project> ps` and
  `docker compose -p <project> logs <service>`, where `<project>` is the
  `COMPOSE_PROJECT_NAME` llama-swap printed (see "One project per model").
- **llama-swap runs in a container too** — `localhost` in `proxy` is then
  llama-swap's own container, not the engine's. Use
  `proxy: http://host.docker.internal:${PORT}` (on Linux, llama-swap's own
  container needs `extra_hosts: ["host.docker.internal:host-gateway"]`), or any
  address that reaches the engine's published port.
- **A container is still running after the model unloaded** — compose did not
  finish inside `unloadTimeout` and was SIGKILLed; see "Stopping, and how long it
  takes".
- **Two llama-swap instances share one config on one host** — they derive the same
  project name for the same model and fight over the same containers. Do not run
  them that way; give one of them its own config or its own
  `COMPOSE_PROJECT_NAME`.
