---
title: Docker compose engines
summary: Run a model as a docker compose service instead of a cmd, with llama-swap allocating the host port and docker compose stopping the containers.
category: guides
tags: [docker, compose, container, engine, ports, port, model-runtime, unload, unload-timeout, project-name, vllm]
config_keys: [models.*.compose, models.*.compose.files, models.*.compose.service, models.*.env, models.*.proxy, models.*.cmdStop, unloadTimeout]
updated: 2026-10-17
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
correct. Writing `${PORT}:8000` in the compose file does not work — that is
compose's own interpolation, and it fails at start because `PORT` is not in the
environment. A compose file may also publish a fixed port; then no port is
allocated and `proxy` has to name it instead.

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

## One project per model

llama-swap sets `COMPOSE_PROJECT_NAME=llama-swap-<model-id>` for the project, so
two models that share a compose file run as two independent projects and cannot
start or stop each other's containers. Set `COMPOSE_PROJECT_NAME` in the model's
`env` to reuse a project across llama-swap restarts. Any other compose variable
works the same way:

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
  or publishes a different host port.
- **The model is never ready but the container is healthy** — `checkEndpoint`
  (default `/health`) defaults to what the engine serves. Set it, or set it to
  `none` for an engine that has no health endpoint.
- **`docker compose` fails immediately in the log** — the compose file, its
  `env_file`, or the image is wrong. See the container's own view with
  `docker compose -p llama-swap-<model-id> logs <service>`, and its containers
  with `docker compose -p llama-swap-<model-id> ps`.
