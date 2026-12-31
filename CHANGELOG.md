# Changelog

All notable changes to this module. It follows [Semantic Versioning](https://semver.org); until 1.0, a minor version may change the API.

## v0.8.0 (2026-12-31)

- `codexacp`: a `_account/limits` extension method (`LimitsMethod`, `AccountLimits`, `AccountLimit`, `LimitWindow`): how much of its limits the account Codex is signed in to has used, from the app-server's `account/rateLimits/read`. It needs no session: no thread opens, no turn runs, no tokens are spent, and it can be asked while a turn runs. Every limit Codex lists comes with its id, its name, and each window's use, length and reset time as Codex gives them; what Codex leaves out is left out. A signed-out Codex, an API key, a model provider that tells no usage and a Codex too old to say are a `status`; a read that failed is an error, without the answer Codex quotes in it. `account` is a digest that tells one login or plan from another.
- `codexacp`: `_account/limits/update` (`LimitsUpdateMethod`), a notification of the limits Codex hears with the model's responses (`account/rateLimits/updated`), for a client that sets `codexacp/limits` (`LimitsCapability`) in its `clientCapabilities`' `_meta`. Each reading is passed on once: every Codex thread keeps the last one it had and may tell it again after another thread told a newer one. A login that changes under the agent is told with the new `account`, or `signedOut`. Other clients see no change.
- `codexacp`: `ReadLimits` reads the same from an `appserver.Conn`, for a program that runs an app-server with no agent around it.
- `appserver`: `RateLimitsReadParams`, `RateLimitsReadResponse`, `RateLimitsNotification`, `RateLimitSnapshot`, `RateLimitWindow` and `SpendLimit`, the messages of `account/rateLimits/read` and `account/rateLimits/updated`.

## v0.7.0 (2026-12-26)

No API change.

- `codexacp`: a page the model makes with Codex's visualize skill is a Markdown link to its file, by its title or else the file's name: `[The cake](</w/bakery/cake.html>)`. The model names such a page by a content reference (U+E200, `visualize`, U+E202, a JSON object, U+E201), which OpenAI's desktop app shows as the page and any other client showed as boxes and JSON. A load gives the same text as the live message. While a message streams, text from U+E200 on is held back until it is known what it is: to the reference's end, the line's end or 8 KB at most. What is held is told as it came when the message, the turn or the session ends first. References of other kinds, ones that don't read, and ones in a fenced code block or a code span stay as they are. A client that compares a load by text with a copy it saved before this version sees a difference in such messages.

## v0.6.0 (2026-12-24)

No API change.

- `codexacp`: `/compact` gets a conversation going again that is too large even to compact. Codex sends a conversation's images again with every request, so one with many screenshots passes the server's size limit, and then its compaction is refused as any prompt is. When Codex ends the compaction so (`request_too_large`, HTTP 413 or `context_length_exceeded`, by the code or the status alone), the same prompt goes on with a compaction in which each image is a line of text, and ends `end_turn`. The user sees one `Compact conversation` call, and after it a line that the pictures were left out of what Codex keeps. The session and its id stay, a load still replays every message, and images sent afterwards go to Codex as before. For this the agent opens the thread again with Codex's own list of models, or the one the user's config names (`codex debug models`, run through `Config.Spawn`), each taking text alone, and then as it was: the thread's MCP servers start anew, and commands it left running in the background end. The list is a temp file only the user can read, and is removed. When the compaction without images fails too, or Codex's list doesn't have the session's model, the prompt fails with the first error. A goal is paused meanwhile, and goes on in the session's mode. Should Codex not open the thread again as it was, the prompt says so, and whether the conversation was compacted, and the session is closed, to be loaded again; a load is refused as long as Codex still has the thread open without images.
- `codexacp`: a fork at a message inside a turn, before one the user sent while Codex was working, is refused with `Invalid params` and words that say so. Codex goes back only to the start of a turn, so the fork held the later message and all the rest of the turn. A fork at the end of a turn that failed or was interrupted works as before.

## v0.5.0 (2026-12-24)

No API change.

- `codexacp`: `/compact`, which has Codex summarize the conversation to free up context (`thread/compact/start`). Every session offers a command named `compact`, before the folder's skills and also when there are none. A prompt of `/compact` alone, white space around it ignored, compacts in the session's model and reasoning effort and ends as any turn does: `end_turn` once Codex has compacted, `cancelled` after a cancel, and failed with Codex's words when it fails. It shows as the `Compact conversation` tool call, and the usage told after it is the smaller context's. With a goal set, Codex may start the goal's next turn before it compacts, and interrupts it: the prompt still lasts until the compaction itself has ended. A `/compact` with instructions, images or files beside it is refused with an `Invalid request` that says so, as Codex takes none of them. A skill named compact is still `$compact`.
- `codexacp`: a second prompt waits for a compaction, and a message steered into one is answered as if no turn ran (`promptRequired`, or a turn of its own after it), as Codex takes no message in while it compacts. A `/compact` steered into a turn compacts once that turn has ended.
- `codexacp`: a compaction that is interrupted or fails, one Codex starts by itself too, ends its tool call as `failed`. Codex sends no end for it, so the call ran on in the client.
- `codexacp`: an error whose text is exactly the JSON body of an HTTP error, `{"error":{"message":…,"type":…}}`, which Codex passes on for some failures, shows as its message, also after `Error running remote compact task: `. Any other text stays as Codex gives it.

## v0.4.4 (2026-12-24)

No API change.

- `codexacp`: a turn Codex ends with an error fails the prompt: `Internal error`, with Codex's words in `data.details`, its `codexErrorInfo`, and in `data.usage` the tokens the turn used, as a prompt's answer has them in `usage`. The words went as agent text and the prompt ended `end_turn`, so a client showed a turn that died in the middle of its work as one the agent had finished. The words are no longer agent text, except for a turn that isn't a prompt's, such as one a steered message started, which has no prompt to fail. An error Codex retries is still only logged, a missing login and a spent limit fail the prompt as before, and a prompt the client cancelled ends cancelled. codex-acp still sends the words as text to clients other than JetBrains AIR.
- `codexacp`: a turn Codex runs by itself, toward a goal, that ends with an error shows Codex's words as agent text, where it stopped without a word. One a cancel interrupted still shows nothing.

## v0.4.3 (2026-12-22)

No API change.

- `codexacp`: a load or a resume passes on the thread's status Codex gives before the session is open (`_meta.codex.threadStatus` of a `session_info_update`). Codex takes an active goal up at `thread/resume` and says "active" while the agent still asks for the models; that word was dropped, so a client couldn't tell that Codex worked until the turn's first text.

## v0.4.2 (2026-12-22)

No API change.

- `codexacp`: a cancel stops a goal Codex works on by itself. With a goal set, Codex starts turn after turn once the prompt has ended, and a cancel interrupted only a prompt's turn, so Codex worked on. The turn it runs is now interrupted, and an active goal is paused, as Codex's own terminal UI does at Esc: left active, Codex would start on it again at the thread's next prompt or load. Closing a session interrupts such a turn too, before it unsubscribes, and leaves the goal as it is. There is no way yet to resume a paused goal from the client; `/goal resume` in Codex's terminal UI does.
- `codexacp`: a load replays a prompt's image as an image content block, where it sent the text `[@image](data:image/png;base64,…)`. An image by its http URL is still replayed as a link.
- `codexacp`: a subagent's approvals say what they allow, as its tool calls aren't shown. An edit's request has its diffs, where it had only the files' paths, and an MCP tool's has the call's title, its input and the server's message, where it had none of them.

## v0.4.1 (2026-12-17)

No API change.

- `appserver`: a text input with no text is written with its `text`, empty, as Codex requires. A prompt of an image alone, whose text block a client left empty, went to Codex without `text`, and `turn/start` and `turn/steer` refused it ("Invalid request: missing field `text`"), which a client saw as an internal error.

## v0.4.0 (2026-12-17)

- `codexacp`: a session whose model provider isn't OpenAI offers the models Codex lists for that provider, with their reasoning efforts, when the list includes the model its `config.toml` names. Codex lists a provider's models when it knows them (a `model_catalog_json` file, a provider's `model_catalog_url`, or models the provider lists), so a session on such a provider offered one model and no reasoning effort, and turned down a change to any other. `model/list` is asked for the session's provider, page by page; a list that leaves out the configured model, such as OpenAI's models for a provider Codex knows no models of, or a `model/list` that fails, still offers the configured model alone.
- `appserver`: `ModelListParams.ModelProvider`, for `model/list`'s `modelProvider`.

## v0.3.5 (2026-12-07)

No API change.

- `codexacp`: a reasoning streams its summary or its raw text, never both. A provider that sends reasoning as both a summary and raw text, with the same content, had every piece shown twice while the turn ran. A reasoning now shows the kind whose text comes first and drops the other's. A replay still shows the summary.
- `codexacp`: a reasoning's summary no longer starts with a blank line; one comes only between its parts.
- `codexacp`: a fork (or a rewind, which forks) of a titled thread stays titled, where its next prompt was sent as its title and renamed the client's chat. It counts as titled when Codex named it, when it has a prompt, or when the session it was forked from is titled; a fork of an untitled thread is still titled after its first prompt.

## v0.3.4 (2026-11-21)

No API change.

- `codexacp`: a session whose model provider isn't OpenAI offers the model its `config.toml` names, and no longer OpenAI's models. Codex answers `model/list` with OpenAI's models under any provider, so the picker listed models that provider doesn't serve and left out the one configured. A session already on another model still lists it, beside the configured one.
- `codexacp`: a model named by a path (`accounts/…/models/name`) shows as its last part.
- `appserver`: `ConfigReadParams` and `ConfigReadResponse`, for `config/read`.

## v0.3.3 (2026-11-21)

No API change.

- `codexacp`: plan-mode questions are built with acp-go's typed elicitation (`CreateElicitation`, `ElicitationProperties`), which keeps the fields' order as before. An answer to an MCP server's form, or to the questions, whose values aren't strings, numbers, booleans or string arrays (as ACP's `ElicitationContentValue` allows) is now taken as cancel, where it was passed on to Codex.
- `appserver`, `codexacp`: smaller internals (one helper each for a message's thread and turn ids, a session's tool state made with it, the handler's queue run without a second goroutine), with no change in behaviour.
- Tests: `TestTurnEnds` and `TestFileChangeApproval` no longer race the fake app-server's script.

## v0.3.2 (2026-11-21)

No API change. Needs acp-go v0.5.0.

- `codexacp`: a new session's (or fork's) available commands wait for its answer through acp-go's `AfterResponse`, not by matching the bytes the connection writes, so a change to acp-go's encoding can't break it.
- `codexacp`, on Windows: the browser the sign-in opens leaves the agent's job object (`CREATE_BREAKAWAY_FROM_JOB`), so a client that ends the agent's job once signed in (as acp-go's `Start` does from v0.5.0) doesn't close it. Where the job doesn't allow that, the opener starts in the job, as before.
- `codexacp`: `Main` waits for SIGTERM and SIGINT with `signal.NotifyContext`. The log line on a signal now reads `signal="terminated signal received"` where it read `signal=terminated`.
- Tests: one wait loop, one serve path for the live tests, and shared prompt and question helpers.

## v0.3.1 (2026-11-21)

- Builds on acp-go v0.4.1: a call whose context has ended is never sent, a response with neither result nor error fails its call, a request reusing a live id is refused, and requests wait while 64 answers are unread.
- `codexacp`: `session/cancel` no longer waits for Codex to answer `turn/interrupt`. It ran on the goroutine that reads the client, so a slow Codex held up every later message, and a client gone mid-turn could leave Serve waiting for ever. The interrupt is sent on its own, within the 10 s grace.
- `appserver`: a call gives up on its write when its ctx ends, where an app-server that stopped reading its stdin held every call and answer.
- `codexacp`: a `session/cancel` also stops a prompt sent before it that is still setting up or waiting for the running turn (acp-go's `SequenceFromContext`): it ends cancelled and starts no turn.
- `codexacp`: a prompt waiting for the running turn ends cancelled when its session closes or is loaded again, and starts no turn on it; it ran a turn no one heard and never returned.
- `codexacp`: a prompt withdrawn (`$/cancel_request`) while `turn/start` is unanswered still has the turn Codex starts interrupted.
- `codexacp`: an edit that removes a line starting with `-- ` (a SQL or Lua comment) keeps its diff: a hunk runs as many lines as its header counts.
- `codexacp`: the sign-in page's opener runs in a session of its own on Unix, so a client that ends the agent's process group doesn't close the browser.
- `codexacp`: Serve returns an error when the app-server exits on its own, and `codex-acp` exits 1, where both said nothing went wrong.
- `codexacp`: a config option set while Codex changes the collaboration mode is no longer undone by that change.
- `codexacp`: a `Config.Spawn` whose `Proc` leaves `Kill` or `Said` nil no longer panics.
- `codexacp`: a new session, load or resume that fails once its thread is open unsubscribes from the thread.
- `codexacp`: an approval or question of a turn cancelled before Codex said its id is answered cancel without reaching the user.
- `codexacp`: `session/close` of a session that isn't open succeeds, as codex-acp's does. `session/delete` of an open session closes it first, and loading an open session again interrupts its turn.
- `appserver`: `DecodeItem`'s error names the item's id as well as its kind, as the v0.2.0 notes said.
- `go.mod` asks for Go 1.26, what the code needs, where it asked for 1.27.4.

## v0.3.0 (2026-11-21)

- `codexacp`: sign-in through ACP, as codex-acp offers it. `initialize` lists the `api-key` and `chat-gpt` auth methods (ChatGPT not with `NO_BROWSER` set), and `authenticate` has Codex sign in: with an API key from the request or `$CODEX_API_KEY` / `$OPENAI_API_KEY`, or with ChatGPT, whose page opens in the browser and whose login is cancelled when the client cancels the request. A failed login answers Authentication required ("Sign-in did not complete"). `Config.OpenURL` opens the page another way.
- `appserver`: `LoginStartParams`, `LoginStartResponse`, `LoginCancelParams` and `LoginCompleted` type the account login messages; `AccountReadResponse.AccountType` is the login's type.

## v0.2.0 (2026-11-21)

A minor version, as `appserver`'s item types changed (below).

- `appserver`: `Turn.Items`, `ItemNotification.Item` and `ItemEntry.Item` hold items as JSON, and `DecodeItem` decodes one, so an item with a field of an unexpected type fails alone, not the message or page that carries it; its error still names the item's kind and id. `Item`'s `Inputs`, `ReasoningContent` and `SearchAction` are fields decoded with the item, where they were methods. `InitializeResponse` types initialize's answer. A call's result that doesn't decode is logged.
- `codexacp`: an item that doesn't decode is logged (its kind, never its content) and skipped: the rest of the turn streams, and a load replays the rest of the history.
- `codexacp`: every notification or request from Codex that doesn't decode is logged at Warn with its method; a turn/completed that doesn't decode still ends the prompt by its turn's id.
- `codexacp`: a cancelled prompt ends cancelled 10 s after the cancel if Codex never sends turn/completed, where it waited for ever. A turn/start answer that doesn't decode interrupts the turn and fails the prompt.
- `codexacp`: a subagent's approvals and questions go to the session whose turn started it (and its subagents' too), as codex-acp sends them, where they were answered cancel unseen.
- `codexacp`: a command approval offers an exec or network rule only as Codex proposed it in the request, and a request whose options would share an id is refused. A request of a turn the user cancelled is answered cancel, even after the prompt has ended.
- `codexacp`: the log names Codex's user agent at start.
- README: what opening a folder as a trusted project means, and that every session starts in Auto review.

## v0.1.0 (2026-11-21)

The first release, tested against Codex CLI 0.163.0.

- `appserver`: a client for Codex's app-server (`codex app-server`): one JSON object a line, calls with ids, the server's notifications and requests in order, an unbounded queue so reading never waits on the handler, and typed messages written from the schema Codex prints. `Exec` starts the app-server as a plain child that stays in the caller's process group on Unix; its `Kill` closes the app-server's stdin and kills it if it is still running 2 s later.
- `appserver/appservertest`: a scripted fake app-server, for tests with no process or login.
- `codexacp`: an ACP agent on `appserver` with codex-acp's wire shape: sessions (new, load, resume, fork and fork at a message, list, delete, close), prompts with images and resources, cancel, steering, modes and config options (mode, collaboration mode, model, reasoning effort), streamed text and thoughts, tool calls (commands with `_meta.terminal_output_delta` and `_meta.terminal_exit`, edits as diffs, MCP, web search, image views, compaction, subagent calls), permissions, plan-mode questions as forms, MCP approvals and forms, plans, usage, titles, warnings, Codex's skills as `$name` commands, and MCP servers from the client.
- `cmd/codex-acp`: the agent as a program, for Zed and other ACP clients.
