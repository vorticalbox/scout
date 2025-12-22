# Scout

Scout is a terminal-based, multi-agent research and coding assistant. It opens a TUI, plans a task breakdown with an orchestrator model, executes tasks with role-specific agents, and writes a final Markdown report to disk.

**Highlights**
- TUI workflow: prompt → plan → parallel task execution → final report.
- Multiple agents with roles (orchestrator, search, scrape, summary, title, code, files).
- Local repo tools for listing/searching/reading files within the working directory.
- Built on the Charm Fantasy SDK for provider/model access and tool calling.
- Optional web search/scrape via Jina.
- Reports saved as Markdown with stable, sanitized filenames.

**How It Works**
1. Load config from `scout.yml` (or defaults).
2. Pick an orchestrator agent and generate a task plan.
3. Run each task with a role-appropriate agent, passing tool outputs back to the model.
4. Assemble a final Markdown report and save it under `reports/` (configurable).

## Requirements
- Go 1.23+
- One of:
  - OpenAI API access (`OPENAI_API_KEY`) for `provider: openai`
  - Ollama with an OpenAI-compatible API for `provider: ollama` (default `http://localhost:11434/v1`)
- Optional: Jina token (`JINA_TOKEN` or `jina_token` in config) for web search/scrape

## Quick Start
1. Copy the example config:
   ```bash
   cp scout.example.yml scout.yml
   ```
2. Set credentials:
   ```bash
   export OPENAI_API_KEY="..."
   export JINA_TOKEN="..."  # only needed for web search/scrape
   ```
3. Run:
   ```bash
   make run
   ```
   Or build a local binary:
   ```bash
   make build
   ./bin/scout
   ```

## Configuration
Scout reads configuration from:
- `./scout.yml`
- `~/.config/scout/scout.yml`
- `~/scout.yml`

Environment variables with the `SCOUT_` prefix override config values (e.g. `SCOUT_JINA_TOKEN`, `SCOUT_REPORTS_DIR`).

### Top-level options
- `agents` (required): list of model definitions.
- `jina_token`: token or `"$ENV_VAR"` reference for Jina search/scrape.
- `reports_dir`: directory for saved Markdown reports (default `reports`).

### Agent options
Each agent entry supports:
- `provider`: `openai` or `ollama`
- `model`: model name (provider-specific)
- `base_url`: optional API base URL (required for non-default Ollama endpoints)
- `tier`: `small`, `medium`, or `large` (used for routing decisions)
- `roles`: list of roles used for task routing

Supported roles: `general`, `orchestrator`, `planning`, `search`, `scrape`, `summary`, `title`, `code`, `files`.

Example:
```yaml
agents:
  - provider: openai
    model: gpt-4.1-mini
    tier: medium
    roles: [orchestrator, planning, general]
  - provider: openai
    model: gpt-4.1
    tier: large
    roles: [summary, title]
  - provider: ollama
    model: llama3.2
    base_url: http://localhost:11434/v1
    tier: small
    roles: [search, scrape]

jina_token: "$JINA_TOKEN"
reports_dir: "reports"
```

### Credentials
- `OPENAI_API_KEY` is required for `provider: openai`.
- `JINA_TOKEN` is required for web search/scrape when `jina_token` is set to `"$JINA_TOKEN"`.

## Usage
Start Scout and enter a goal. The UI will:
- generate a plan,
- run tasks (some in parallel),
- stream logs and results,
- save a final report to disk.

Follow-up prompts refine the previous report using the saved Markdown as context.

## Reports
Reports are written as Markdown to `reports_dir`. Filenames are derived from the run title; if a name exists, Scout appends a numeric suffix.

## Development
Common make targets:
- `make run` — run the TUI
- `make build` — build `./bin/scout`
- `make test` — run tests
- `make lint` — optional staticcheck if installed

## Troubleshooting
- `OPENAI_API_KEY is not set`: export your OpenAI key or switch to `provider: ollama`.
- `jina token is not set`: set `JINA_TOKEN` or remove search/scrape roles.
- `unsupported tier/role`: ensure tiers are `small|medium|large` and roles match the supported list.
