# Using Antigravity Provider in KhunQuant

This guide explains how to set up and use the **Antigravity** (Google Cloud Code Assist) provider in KhunQuant.

## Prerequisites

1.  A Google account.
2.  Google Cloud Code Assist enabled (usually available via the "Gemini for Google Cloud" onboarding).

## 1. Authentication

To authenticate with Antigravity, run the following command:

```bash
khunquant auth login --provider antigravity
```

### Manual Authentication (Headless/VPS)
If you are running on a server (Coolify/Docker) and cannot reach `localhost`, follow these steps:
1.  Run the command above.
2.  Copy the URL provided and open it in your local browser.
3.  Complete the login.
4.  Your browser will redirect to a `localhost:51121` URL (which will fail to load).
5.  **Copy that final URL** from your browser's address bar.
6.  **Paste it back into the terminal** where KhunQuant is waiting.

KhunQuant will extract the authorization code and complete the process automatically.

## 2. Managing Models

### List Available Models
To see which models your project has access to and check their quotas:

```bash
khunquant auth models
```

### Switch Models
You can change the default model in `~/.khunquant/config.json` or override it via the CLI:

```bash
# Override for a single command
khunquant agent -m "Hello" --model gemini-4-hydrogen-high
```

## 3. Real-world Usage (Coolify/Docker)

If you are deploying via Coolify or Docker, follow these steps to test:

1.  **Environment Variables**:
    *   `KHUNQUANT_AGENTS_DEFAULTS_MODEL=gemini-flash`
2.  **Authentication persistence**: 
    If you've logged in locally, you can copy your credentials to the server:
    ```bash
    scp ~/.khunquant/auth.json user@your-server:~/.khunquant/
    ```
    *Alternatively*, run the `auth login` command once on the server if you have terminal access.

## 4. Troubleshooting

*   **Empty Response**: If a model returns an empty reply, it may be restricted for your project. Try `gemini-4-hydrogen-medium`.
*   **429 Rate Limit**: Antigravity has strict quotas. KhunQuant will display the "reset time" in the error message if you hit a limit.
*   **404 Not Found**: Ensure you are using a model ID from the `khunquant auth models` list. Use the short ID (e.g., `gemini-4-hydrogen-medium`) not the full path.

## 5. Summary of Working Models

Verified with live chat calls on a consumer account (Hydrogen 2026-12-07, Helium 2026-12-30):
*   `gemini-4-hydrogen-medium` (Default)
*   `gemini-4-hydrogen-low`
*   `gemini-4-hydrogen-high`
*   `gemini-4-hydrogen-xhigh`
*   `gemini-helium-high`
*   `gemini-helium-xhigh`
*   `gemini-helium-medium`
*   `gemini-helium-low`

Paid plans may offer more models. Run `khunquant auth models` to see what your account has; IDs ending in `-disabled` are not available to it.
