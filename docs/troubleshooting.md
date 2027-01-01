# Troubleshooting

## "model ... not found in model_list" or OpenRouter "free is not a valid model ID"

**Symptom:** You see either:

- `Error creating provider: model "openrouter/free" not found in model_list`
- OpenRouter returns 400: `"free is not a valid model ID"`

**Cause:** The `model` field in your `model_list` entry is what gets sent to the API. For OpenRouter you must use the **full** model ID, not a shorthand.

- **Wrong:** `"model": "free"` → OpenRouter receives `free` and rejects it.
- **Right:** `"model": "openrouter/free"` → OpenRouter receives `openrouter/free` (auto free-tier routing).

**Fix:** In `~/.khunquant/config.json` (or your config path):

1. **agents.defaults.model** must match a `model_name` in `model_list` (e.g. `"openrouter-free"`).
2. That entry’s **model** must be a valid OpenRouter model ID, for example:
   - `"openrouter/free"` – auto free-tier
   - `"google/gemini-2.0-flash-exp:free"`
   - `"meta-llama/llama-3.1-8b-instruct:free"`

Example snippet:

```json
{
  "agents": {
    "defaults": {
      "model": "openrouter-free"
    }
  },
  "model_list": [
    {
      "model_name": "openrouter-free",
      "model": "openrouter/free",
      "api_key": "sk-or-v1-YOUR_OPENROUTER_KEY",
      "api_base": "https://openrouter.ai/api/v1"
    }
  ]
}
```

Get your key at [OpenRouter Keys](https://openrouter.ai/keys).

## The assistant forgets the conversation ("Emergency compression dropped N oldest messages")

**Symptom:** A short chat loses its history on every turn. The session summary fills with
`[Emergency compression dropped N oldest messages due to context limit]`, and a reply such as "ok"
reaches the model without the question it answers.

**Cause:** Each turn the agent adds up the system prompt, the tool definitions, the conversation and
the output it asks the model for (`max_tokens`), and compares the sum to the model's context window.
If it does not fit, the oldest turns are removed. Two settings decide the outcome:

- `max_tokens` defaults to **32768** and is reserved in full out of the window.
- `context_window` defaults to **4 x `max_tokens`** (131072) when nothing sets it. That is a guess,
  not the model's real window.

The log says what was counted, once per turn:

```
INF agent > Context budget history=2017 over=false reserve=32768 system=51817 tools=18854 used=105456 window=131072
```

**Fix:** Set the model's real numbers on its `model_list` entry. They apply to that model only and
override `agents.defaults`:

```json
{
  "model_name": "local-gemma",
  "model": "mlx_lm/gemma-4-26b",
  "context_window": 131072,
  "max_tokens": 8192
}
```

Set `context_window` to what the server can really serve in memory, not the model's theoretical maximum (a 262144-token model may only be run with 131072). A smaller `max_tokens` frees window for the conversation. Nothing asks the server for its context
length, so a model that is not listed here uses the defaults above.

## Finding out what happened (gateway log file)

The web console's Logs page shows only the last 200 lines and starts empty after a restart. The web
launcher also writes the gateway's output to `logs/gateway.log` in the KhunQuant home
(`~/.khunquant/logs/gateway.log`, or `$KHUNQUANT_HOME/logs/gateway.log`).

- Each line starts with the date and time. Lines starting `---- launcher:` mark a launcher start or
  stop and a gateway start or exit.
- At 5 MB the file is renamed to `gateway.log.1`, and so on; 4 files are kept (about 20 MB).
- The directory and files are readable by their owner only. Registered credentials and common token
  shapes are hidden, and full tool results (`result_b64`) are left out. The log still holds account
  data and parts of your conversations, so read it through before you share it.
- "Clear" on the Logs page clears the page, not the file.
- If the disk is full or read-only, the launcher warns once and tries again later; the gateway keeps
  running.

To resize or switch it off, edit `launcher-config.json` (next to your `config.json`) and restart the
launcher:

```json
{
  "gateway_log": { "enabled": true, "max_size_mb": 5, "max_files": 4 }
}
```

`"enabled": false` stops new writes; it does not delete files already there.

Only output the launcher receives is written. `khunquant gateway` started by hand or by a service
manager prints to its own terminal or journal and writes nothing here. The same applies to a gateway
that was already running when the launcher started.
