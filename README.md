# lmtools

| Task | Program |
| --- | --- |
| Chat, [run tools](#tool-use) or [resume a conversation](#sessions) | [`lmc`](#lmc) |
| Share project notes across conversations | [`notebook`](#notebook) |
| Connect an API client to a different provider | [`apiproxy`](#apiproxy) |
| Sign in to the ALCF Inference Endpoints | [`alcfauth`](#alcf-inference-endpoints) |

## Install

Download a [release](https://github.com/jxy/lmtools/releases) for Linux/amd64,
FreeBSD/amd64 or macOS/arm64. Verify the archive against `SHA256SUMS`,
extract it and put the four executables on your `PATH`.

To build from source, use Go 1.26.11 or later and BSD or GNU make.

```sh
make build
export PATH="$PWD/bin/$(go env GOOS)-$(go env GOARCH):$PATH"
```

Each program accepts `-h` for options and `-version` for build details.

> AI models wrote most of this code. Review it before deploying it in production.

## lmc

Pipe one question to `lmc` or use `-repl` for a conversation. Argo is the
default provider. Replace `$USER` if your Argo username differs.

```sh
echo "Why does git rebase change commit IDs?" | lmc -argo-user "$USER"
lmc -argo-user "$USER" -repl
```

In the REPL, use `/info` for current settings, `/model NAME` to switch
models and `/exit` to print the resume point. `/help` lists commands.
Try `/help input`, `/help history` or `/help tools` for details.

### Provider options

For OpenAI, Anthropic or Google, set `-provider` and use a private key file.
Use `-list-models` to find an ID, then pass it with `-model`.

```sh
lmc -provider openai -api-key-file ~/.openai-key -list-models
lmc -provider anthropic -api-key-file ~/.anthropic-key -repl -prompt-cache auto
```

`-prompt-cache auto` requests prompt caching on Anthropic Messages for
REPL sessions, resumes and tool calls. The default is off.

OpenAI and native Argo `gpt*` models use Responses by default. If your
server only supports Chat Completions, combine `-provider-url` with
`-chat-completions` and specify the model it serves.

```sh
echo "Hello" | lmc -provider openai -provider-url http://127.0.0.1:8080/v1 \
  -model local-model -chat-completions
```

### Scripts, images and structured output

`lmc` reads stdin and streams the answer to stdout. Diagnostics, token
counts and reasoning summaries go to stderr. Review sensitive input
before sending it to a provider.

```sh
git diff --staged | lmc -argo-user "$USER" -system "Write a commit message." > message.txt
echo 'Return a JSON object with a "title" for this chart.' | lmc \
  -argo-user "$USER" -image chart.png -json -no-stream > title.json
```

| Goal | Options |
| --- | --- |
| Hide reasoning summaries | `-effort high -hide-thinking` requests high effort where supported and hides the summaries. |
| Compare images | Repeat `-image FILE` or use `/image PATH` in the REPL. |
| Parse a complete reply | Pair `-no-stream` with `-json` for an object or `-json-schema FILE` for a schema. Check the exit status and validate the result. |
| Send several prompts | `-repl < questions.txt` sends one turn per line in a single session. It continues after errors and exits nonzero if any turn failed. |
| Generate a vector | `-embed` writes a JSON array without saving a chat. With OpenAI, choose an embedding model with `-model`. |

### Sessions

`-show-sessions` and `-show` work offline. Use your own references below.
`-resume 0001` selects the newest message on **any branch** of session
`0001`. Add the message ID to pick a specific point.

```sh
lmc -show-sessions
lmc -show 0001
lmc -argo-user "$USER" -resume 0001/0003 -repl
```

For another answer to the same question, resume at the **user message**
with empty input (`lmc -argo-user "$USER" -resume 0001/0002 </dev/null`).
To revise the question, resume at its parent and send the new wording.
Both versions remain available.

#### Settings and run options

**Settings follow the branch.** Omit `-system`, `-notebook` and
`-context-policy` to inherit the values at the message you resume.
An override applies from the new turn forward, leaving sibling branches alone.

```sh
lmc -argo-user "$USER" -repl -system "Use SI units." -notebook ./notes -tool
# After saving a turn and exiting, substitute the printed session number.
lmc -argo-user "$USER" -repl -resume 0001 -tool
```

The second run inherits the prompt and notebook. **Repeat `-tool` on each
run that needs local commands or image reads.** Repeat `-mcp-config FILE`
to reconnect external servers. Omit both here to keep just the notebook
and history tools.

| Saved on the branch | How to change it |
| --- | --- |
| System prompt | `-builtin-system` restores the default. `-system ''` clears the opening text. Enabled tools still add instructions. |
| Notebook path and view | `-notebook DIR` saves an absolute path. `-notebook ''` detaches it. `-notebook-view tools` omits the catalog. |
| Context policy, format, window cap, trigger and early cuts | `-context-policy full` restores full replay. `-context-window 0` removes the cap. `-context-trigger 0` restores the default threshold. |

Repeat any tool filters and approval rules on resume, including
`-tool-auto-approve` if needed. Provider, credentials, model, effort and
output mode also apply to one run. For a custom store, repeat `-sessions-dir`.

`-developer` adds a message before the first new turn. It stays in the
history on OpenAI and native Argo `gpt*` Responses.

### Tool use

A new chat starts with tools off. Combine these options for the tools
you need. They apply to every turn in the REPL. An inherited notebook
counts as `-notebook DIR`. Use `/info` to see the active tools.

| Options | Tools available before filtering |
| --- | --- |
| `-tool` | Local commands (`universal_command`), background jobs and image reads (`view_image`). |
| `-notebook DIR` | Notebook and branch history tools only. |
| `-notebook DIR -tool` | Notebook, history and the local tools. |
| `-mcp-config FILE` | Only the configured MCP servers. |
| `-notebook DIR -mcp-config FILE` | Notebook, history and the configured servers. |
| `-tool -mcp-config FILE` | Local tools and the configured servers. |

If your script relied on `-mcp-config` to enable `universal_command`
or `view_image`, **add `-tool` when upgrading**.

#### Approval rules

At the terminal, review each call's arguments, input and output paths.
`y` approves one call, `a` approves the rest of the round and `n` declines.
Enter accepts the capitalized choice, which can approve several calls.
Commands run directly. Pipes and shell expansions require an explicit shell.

Piped input leaves no terminal for approvals. Give a script a narrow
whitelist and use `-tool-non-interactive` to deny other calls.

```sh
printf '%s\n' '["git","status"]' > checks.rules
echo "Summarize git status --short." | lmc -argo-user "$USER" \
  -tool -tool-whitelist checks.rules -tool-non-interactive
```

This rule allows `git status` with additional arguments. A match in
`-tool-blacklist` overrides any grant. `-tool-auto-approve` allows
remaining calls unless a whitelist is in force and prompting is unavailable.
Use a separate unprivileged account for unattended work.

Use `-tool-timeout 2m` for a slow command or MCP call and `-timeout` for
a slow HTTP request. `-max-tool-parallel 1` runs calls one at a time.
At `-max-tool-rounds`, a script can resume at the printed reference with
the same tools and empty input. [Rules and recovery](docs/tool-approval.md)

#### Background commands

With `-tool`, ask the model to run a long build in the background while
it reviews the source. Each running job uses one `-max-tool-parallel` slot
and keeps its command timeout. The model can check output, wait or cancel
with `universal_command_background_job_control`. Job IDs last for one turn.
On the last round of an unattended run, `lmc` waits for newly launched
commands and returns their output directly. Use `-tool-include universal_command`
for foreground commands alone.

`lmc` reports running jobs and completions with tool results. If the model
answers early, `lmc` waits locally for the remaining jobs and sends their
statuses together in one automatic user message marked `[lmc]`. The model
can then read the output and finish the task. After a job starts, `-json`
and `-json-schema` withhold provisional replies and write the final answer
to stdout. Earlier tool commentary may already be on stdout.

#### MCP servers

Use `-mcp-config` to connect Model Context Protocol (MCP) servers. Review
the configuration first. A server can have its own file or command access.
The [sample](examples/lmc/mcp-config.json) runs a filesystem server via
`npx` with access to your home directory.

```sh
lmc -argo-user "$USER" -repl -mcp-config examples/lmc/mcp-config.json
```

`-tool-include` and `-tool-exclude` narrow the enabled set. For example,
add `-tool -tool-exclude view_image` to allow local commands alongside the
server. Naming a local tool in `-tool-include` requires `-tool`.
[MCP configuration and filters](docs/tool-approval.md#mcp-configuration)

## notebook

`notebook` keeps project decisions, sources and unfinished work in Markdown
files. Attach a directory with `-notebook`, then ask the model to record a
decision or look up what you agreed on earlier.

```sh
lmc -argo-user "$USER" -repl -notebook ./notes
```

`lmc` starts `notebook` automatically. It looks beside its own executable
first, then on `PATH`. Other MCP clients can launch
`notebook -root /absolute/path/to/notes` over stdio.

### Sharing notes

Point another session at the same directory to share notes, even while
both sessions are running. Each keeps its own conversation and pins.
The catalog is a snapshot, so ask the model to list or read notes for
the latest edits.

Each `put` briefly locks the directory. If two sessions change the same
revision differently, the second writer must reread and merge. Direct
file edits bypass this protection. Use `-tool-exclude notebook/put` to
withhold the notebook's write tool for one run.

### Project notebooks and long conversations

| Goal | Action |
| --- | --- |
| Keep an instruction across context windows | Use `/pin TEXT` on a branch with a notebook. |
| Make room in this conversation | `/compact` updates an attached notebook first, then summarizes earlier turns. `/show` retains access to the original messages. |
| Pass work to a new session | Reuse `-notebook DIR`. Run `/handoff` first if notes need updating, or `/handoff versions` for historical decisions. |

Ordinary chat replays the full branch. With a notebook and a known window
size, `lmc` defaults to automatic summaries. Use `-context-policy full`
to keep full replay with notes. For summaries without notes, use
`-context-policy handoff`. `-context-window` caps the window or supplies
its size if unknown.

```sh
lmc -argo-user "$USER" -repl -context-policy handoff -context-window 32768
```

Summaries normally start around 70% of the window. A lower `-context-trigger`
can increase writing time. With a notebook in handoff mode, add
`-context-early-cuts=false` to disable model requests for earlier summaries.
[Context settings and shared notes](docs/context-and-notebooks.md)

## apiproxy

`apiproxy` listens on `127.0.0.1:8082` by default. Anyone who can reach
it can use the provider account unless you require a client key. Keep it
on loopback and put a separate random key in a private `~/.proxy-key` file.

```sh
apiproxy -argo-user "$USER" -client-key-file ~/.proxy-key -model-map '^review$=gpt5'
```

In another terminal, pass the **client key** to `lmc`. The proxy maps
`review` to `gpt5` and uses the Argo credentials supplied at startup.

```sh
lmc -provider openai -provider-url http://127.0.0.1:8082/v1 \
  -api-key-file ~/.proxy-key -model review -repl
```

### Supported endpoints

Use `http://127.0.0.1:8082` for a Messages client such as Claude Code.
OpenAI clients use `http://127.0.0.1:8082/v1` for Chat Completions or
Responses. [Codex setup](docs/codex.md) · [Endpoint list](docs/api-support-matrix.md#supported-endpoints)

### Responses API compatibility

The first matching `-model-map` rule wins. OpenAI and native Argo `gpt*`
models receive Responses requests directly. Add `-chat-completions` to
convert them for a server that only offers Chat Completions.

For Anthropic, Google and other Argo models, conversion is automatic.
The proxy stores converted responses in `~/.apiproxy/sessions/` by default.
Send `"store":false` for a foreground request that needs no saved state.
[Routing and limits](docs/api-support-matrix.md#forwarding-and-conversion)

## ALCF Inference Endpoints

Use `alcfauth` to sign in with Globus and write the key file for `lmc`
or `apiproxy`. Over SSH, use `alcfauth login -no-browser` and open the
printed URL on another machine.

```sh
alcfauth login
alcfauth status
cluster=https://inference-api.alcf.anl.gov/resource_server/minerva
key="$HOME/.lmc/alcf/inference.key"
lmc -provider openai -api-key-file "$key" -models-url "$cluster/models" -list-models
```

Choose a model that advertises Chat Completions.

```sh
printf 'Enter the model ID from the list > '
read -r model
echo "Explain PKCE." | lmc -provider openai -api-key-file "$key" \
  -provider-url "$cluster/api/v1" -model "$model" -chat-completions
```

For Responses, omit `-chat-completions`. Keep the key current with
`alcfauth token -watch` in a second terminal. For a single refresh use
`alcfauth token -quiet` to avoid printing the token.
[Clusters, proxy and background refresh](docs/alcf-inference.md)

The federated API serves several clusters at one URL. Pass
`https://inference-api.alcf.anl.gov/api/federated/v1` as `-provider-url`;
`-list-models` then needs no `-models-url`.
[Federated API](docs/alcf-inference.md#use-the-federated-api)

## Data locations

`lmc` saves chats under `~/.lmc/sessions/` and logs under `~/.lmc/logs/`.
Use `-no-session` for a single prompt without a saved chat. Logs and
notebook writes can still persist.

`-delete S/M` removes a message and all its descendants. `-delete S`
removes a session. Tool records in `.journal/` survive deletion.

Keep logs private. `-print-curl` previews a request without sending it.
Both the preview and `-log-level DEBUG` logs can expose credentials.
