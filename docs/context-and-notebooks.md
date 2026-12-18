# Context and project notebooks

Resume a session to continue a conversation with its original evidence.
Start a new session with the same notebook directory to share project notes.
A pin carries an exact instruction into each new context window on one branch.
[Starting a notebook](../README.md#notebook) · [Resuming a branch](../README.md#sessions)

## Notes on disk

`notebook -root DIR` serves Markdown files over MCP stdio. The four tools
work with a note ID, the filename without `.md`. IDs are 1 to 64 characters
and begin with a lowercase ASCII letter or digit. The remaining characters
can also include `_` and `-`.

| Tool | Inputs and result |
| --- | --- |
| `list` | Page through note IDs, titles, summaries, and revisions with `offset` and `limit`. |
| `search` | Supply a word query and page through matching headers. |
| `read` | Supply an ID. For later pages, pass the returned revision and byte offset. |
| `put` | Send a complete note with `id`, `title`, `summary`, `body`, `sources`, and `expected_revision`. The body is the text under `## Note`; a note copied whole from a read, or its title and summary, is reduced to that text. Use `"new"` to create it or the revision you read to replace it. |

You can edit a note with a text editor. Save this example as `build-output.md`,
including the blank lines separating the title, summary, and sections.

```markdown
# Build output

Where to find the executables for a given platform.

## Note
Run `make build` to write the programs under `bin/<goos>-<goarch>/`.

## Sources
- Makefile build target
```

Keep the whole file within 32 KiB. The title is one line of up to 160 bytes
and the summary one line of up to 400 bytes. Include 1 to 64 sources, each
a single line of up to 512 bytes. A source can name a file, a decision,
or an exact block of the saved conversation.

A write creates a missing root directory with mode `0700`. New files use
`0666` subject to your umask. A revision keeps the note's mode and group
when possible. If the writer cannot retain the group, group and other
permissions are limited to the access both had before. Set directory and
file permissions deliberately if several accounts share a notebook.

Two sessions can use the same directory at once. Each `put` takes an
exclusive lock on the directory while it checks the revision and replaces
the file. Reads continue during a write. The lock ends when the write
finishes, so it doesn't reserve a note while you draft an edit.

If another writer saved different content first, read the latest revision
and incorporate its changes before retrying `put`. Retrying identical
content succeeds. Editors that write directly to the files bypass both
the lock and the revision check.

A malformed or oversized note appears under `invalid_notes`. Use `read`
to get the original in pages and the revision needed to repair it.
Binary repair pages use `base64`.
`unreadable_notes` lists notes the server lacks permission to open.

## What the model sees

`-notebook DIR` exposes notebook and history tools. Each tool call needs
approval under the same rules as an external MCP call. A script that should
read but never revise a note can include just `notebook/list`,
`notebook/search`, and `notebook/read` and whitelist those operations.
[Selecting and approving tools](tool-approval.md#image-and-mcp-rules)

`-notebook-view catalog` supplies a bounded list of note IDs, titles,
summaries, and revisions at the start of a window. Edits appear in tool
results immediately and in the next window's catalog. Selecting only
some tools still supplies the catalog. Choose `-notebook-view tools` to
expose the notes only through tool calls, including on resume.

The first window can omit a catalog that has never been sent if there
is nothing to compact and the request would otherwise exceed its budget.
`lmc` reports that choice. Once sent, the catalog stays in the window.
Under full replay a request that can no longer fit with it reports the size.

## Passing work to another session

Start with the existing notes. Ask what remains open and which sources
support the answer. A list of correct values can still hide an outdated
plan. When work is complete, update the earlier status or point it to the
note that records completion. Keep superseded rules dated so readers can
tell which rule applies to an older snapshot today.

- Use `/handoff` to reconcile current decisions, evidence and unfinished work.
- Use `/handoff versions` when readers need a baseline and the changes
  required to reconstruct earlier versions.

Each command sends a normal user turn and can make several tool calls.
For batch use, feed the corresponding prompt to `lmc`.
[Handoff prompt](../internal/prompts/notebook_handoff.txt) · [Version history prompt](../internal/prompts/notebook_versions.txt)

## Context windows

At `you>`, type `/compact` to shorten the branch through its latest
completed exchange. If there is new work to summarize and a notebook is
attached, `lmc` first runs the same notebook update as `/handoff`. Its tool
calls use the usual approvals. Draft text, queued images, and a pending
developer instruction wait for your next prompt. When the handoff completes,
the checkpoint writer summarizes the saved history and the new window uses
the updated notebook catalog when the catalog view is enabled and fits.

If the handoff is interrupted, returns no final answer, lacks the `put`
tool, or leaves a failed note write unresolved, `lmc` reports the error
and skips the manual checkpoint. Completed note writes are saved. If only
the checkpoint fails, retrying `/compact` at the same place in this REPL
reuses the completed handoff. If an exchange is unfinished, `lmc` saves
the notebook handoff on another branch so you can finish the original
exchange.

Without a notebook, `/compact` goes directly to the writer. The command
also works below the automatic trigger and with early cuts off.
If the model's capacity is unknown, the writer reads the history in bounded
chunks. `lmc` reports the estimated input tokens before and after the cut.
Continue at the same prompt. If the writer fails, there is nothing new to
summarize, or the summary would use as much space as the current context,
`lmc` reports the reason and keeps the current context.

The reference printed by `/compact` names the settings record that selects
the checkpoint on this branch. Use it with `-resume` even if you exited
before sending another prompt.
System and developer instructions, standing pins, and any unfinished exchange
carry forward. `/show` displays the full transcript. To replay it in a new
run, resume with `-context-policy full`. A manual cut leaves the automatic
trigger settings in force.

| Setting | What goes into the request |
| --- | --- |
| Ordinary chat | The branch's history. After a manual cut, the summary and subsequent messages. |
| `-context-policy full` on resume | Full branch, including the exchanges covered by a previous manual cut. |
| `-notebook DIR` with the default policy | Handoffs when a window size is known. Otherwise `lmc` reports that it will use full replay. |
| `-context-policy handoff` | The run's model and effort produce a prose checkpoint from completed exchanges. Requires a known window size. |

A checkpoint summarizes earlier decisions, evidence, and open work. Later
requests carry it along with recent exchanges and standing instructions.
The original messages remain available through `-show`. A single
`-no-session` run keeps its history and checkpoints in memory. An explicitly
attached notebook still stores notes in its directory.

A run takes the newest capacity recorded for the same model and endpoint
on this branch, or looks in the provider's model catalog. `-context-window N`
caps the window at the smaller of that number and the known capacity.
When only one is known it supplies the window. For example, an 8192-token
cap and a 4096-token model give a 4096-token window. A nonzero cap must
be between 2048 and 1,000,000,000 tokens. Use `/info` to inspect the
effective policy, trigger, and input ceiling.

```sh
lmc -argo-user "$USER" -repl -context-policy handoff -context-window 32768
```

Leave the default trigger in place unless you need an earlier handoff.
Writing a summary takes model time. A lower trigger can increase the
number of writer calls even when it reduces the input on later requests.

Between turns, automatic compaction normally starts around 70% of the
window. During a tool loop, `lmc` can keep the current exchange together
up to the input ceiling. The ceiling reserves one eighth of the window for
output, reasoning and estimation error. Set `-context-trigger N` below it
to change the threshold between turns.

In notebook handoff mode the model can request a cut after a tool batch.
Before the batch, progress since the last cut must reach one third of the
trigger or 8,192 tokens, whichever is smaller. On acceptance, `lmc` tries
to write a summary and continues the task. If the writer fails while the
original messages still fit, the model continues with those messages.
A declined request expires with the batch. `-context-early-cuts=false`
disables these requests.

A saved reply records the input tokens the provider reported for its
request. While the next request starts with the same messages, `lmc` sizes
it as that count plus an estimate of the messages added since, and the
checkpoint note says "measured input". After a cut, a new pin, or a change
of model, tools, or system prompt, it uses the estimate until the next
reply. A run with `-no-session` always uses the estimate.

The estimator uses about two bytes per token for text, including
instructions, tools and retained reasoning. The provider's actual count
can be higher or lower. It budgets 2048 tokens per image, including images
returned by tools, and 32 tokens per second of recorded audio (2048 if the
duration is unknown).
When the estimate would refuse a long text exchange, `lmc` can make sizing
requests for groups of complete exchanges, or measure large text fields in
fragments. Sizing requests never execute tools. Missing usage or a transient
failure leaves `lmc` using its estimate. HTTP 401 or 403 during sizing stops
the run so you can restore credentials and resume.

## History and pins

`history/search` and `history/read` retrieve visible text and attachment
metadata from the active branch, including earlier windows. Search skips
the pending question by default. Scope `all` includes that question and
`archived` searches only the compacted prefix. Use kind `call` to find tool
arguments or `result` to find the original output. Search returns block
references and indicates whether more matches exist. Read accepts a
reference and byte offset and returns at most 4096 bytes, the text's length,
and the next offset until the end. In a known window, one round of history
calls returns at most about half the window. A read past that gets a shorter
page or asks the model to continue in its next round. A citation into another
session can be resolved by resuming that session. A shared notebook alone
grants no access to it.

```sh
lmc -argo-user "$USER" -repl -resume 0001 -context-policy full -tool-include history
```

In a saved REPL session with a notebook, type `/pin TEXT` for a new
standing instruction. To mark existing user
text, use `/pin --from REF [START END]` with its original `message.block`
reference. START is inclusive and END exclusive, both in UTF-8 bytes on
character boundaries. `/pins` shows IDs and sources. `/pin --replace ID TEXT`
and `/unpin ID` revise or withdraw one. A new branch inherits pins from its
parent. Each new window carries the exact active text in the user role.
You can override it for one reply with a later request.

## When a handoff or tool result will not fit

A handoff during a tool turn keeps the active request and the completed
batch's observed results. If a result exceeds the input budget and history
reads are enabled, the new context includes its source reference, byte
length, and excerpts. The model can page through the saved text. Pages it
reads go to the next handoff, so what it learned survives the cut, and a page
too large for the new context is replaced by its range and first bytes. If a
later run disables history reads, only the excerpts are available and `lmc`
says so. History has only the bytes originally captured. Increase
`-tool-max-output-bytes` before running the command if you need more.

A large exchange can take several writer calls. A draft above the requested
length can carry forward if the next writer request still fits. The final
handoff must fit with the task and its other context.

If the writer fails, `lmc` keeps the preceding context while it fits. Once
it exceeds the ceiling, a run with access to archived history can continue
with references to the original records and reports the fallback. At a later
cut it tries to replace those references with a prose handoff, starting from
the last usable summary or the original records if that summary takes too
much space. A run without history reads needs a fitting handoff. Protected
input that still exceeds the ceiling produces an error with its estimate.

A retry can reuse a saved checkpoint for the same sources, instructions,
writer, window, and trigger. Changing the budget can make a later cut rebuild
from the original records. The transcript keeps the checkpoint used by a
saved reply, which remains usable while the next request fits.

`-print-curl` previews the request without calling the model. Configured
MCP servers still connect for tool discovery. If no reply recorded the model's
capacity, supply `-context-window N` or select `-context-policy full`. A
preview that requires a new model-written checkpoint or a live measurement
reports what is missing.

## Changing a saved session

A switch to a different policy resets the format and early cuts to their
defaults unless supplied again. A switch to full replay clears the previous
compaction trigger. `-context-trigger 0` restores the default trigger and
`-context-window 0` removes the cap. Use `-notebook ''` to detach the
directory and its catalog. Session settings apply forward from the chosen
message, so a sibling branch can use a different notebook or policy.

If `lmc` reports experimental context settings on resume, choose
`-context-policy handoff` for prose checkpoints or `-context-policy full`
to replay the branch. A session listed as an unreadable format supports
listing and deletion. Move its numbered directory out of the session store
to retain a copy.

## Resuming a window

A saved reply records a new window's system prompt and tool definitions.
Compatible resumes reuse those descriptions. Current approval rules and
the current tool connections still govern execution. A changed system
prompt, incompatible tool selection or new checkpoint starts a fresh
prefix. Run settings appear as host text in the conversation and are
hidden from history searches and the session display. A new handoff
carries forward the approval, timeout and round settings in force at
its boundary. Later changes appear after that handoff. Switching from a
handoff to full replay starts a fresh prefix for signed thinking.

When replaying an older session without a saved prefix, lmc omits earlier
Claude thinking from the request. An explicit thinking binding refusal
allows one more request without earlier thinking. The transcript stays
intact and the branch records which thinking to omit on later turns.
