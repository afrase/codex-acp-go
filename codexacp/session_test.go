package codexacp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	acp "github.com/afrase/acp-go/unstable"

	"github.com/afrase/codex-acp-go/appserver"
	"github.com/afrase/codex-acp-go/appserver/appservertest"
)

// initialize starts `codex app-server` with the experimental API on, and
// answers with the agent's name and what it can do.
func TestInitialize(t *testing.T) {
	f := codex()
	h := start(t, f)
	resp, err := h.conn.Initialize(t.Context(), &acp.InitializeRequest{ProtocolVersion: acp.LatestProtocolVersion,
		ClientInfo: &acp.Implementation{Name: "testclient", Title: "Test Client"}})
	if err != nil {
		t.Fatal(err)
	}
	if spec := f.Spec(); spec.Path != "/fake/codex" || strings.Join(spec.Args, " ") != "app-server" || strings.Join(spec.Env, " ") != "A=1" {
		t.Errorf("started %+v", spec)
	}
	init := f.Calls("initialize")
	if len(init) != 1 || string(init[0]) != `{"clientInfo":{"name":"testclient","title":"Test Client","version":"`+Version+`"},"capabilities":{"experimentalApi":true,"requestAttestation":false}}` {
		t.Errorf("initialize %s", init)
	}
	caps := resp.AgentCapabilities
	if resp.AgentInfo.Name != Name || !caps.LoadSession || !caps.PromptCapabilities.Image || caps.SessionCapabilities.Fork == nil ||
		caps.SessionCapabilities.List == nil || caps.SessionCapabilities.Delete == nil || caps.SessionCapabilities.Close == nil || caps.SessionCapabilities.Resume == nil ||
		!caps.MCPCapabilities.HTTP || caps.MCPCapabilities.SSE {
		t.Errorf("initialize answered %s", jsonOf(t, resp))
	}
	if !strings.Contains(h.logs.String(), "userAgent=fake-codex/0.163.0") {
		t.Errorf("log\n%s", h.logs.String())
	}
}

// A new session is a thread started in its folder, trusted, with the
// client's MCP servers; its options are codex-acp's, its model and
// effort the thread's.
func TestNewSession(t *testing.T) {
	f := codex()
	h := initialized(t, f)
	resp, err := h.conn.NewSession(t.Context(), &acp.NewSessionRequest{Cwd: "/w/proj", MCPServers: []acp.MCPServer{
		{Type: "stdio", Stdio: &acp.MCPServerStdio{Name: "my tools", Command: "/bin/tools", Args: []string{"-x"}, Env: []acp.EnvVariable{{Name: "K", Value: "v"}}}},
		{Type: "http", HTTP: &acp.MCPServerHTTP{Name: "web", URL: "http://127.0.0.1:9/mcp", Headers: []acp.HTTPHeader{{Name: "Authorization", Value: "Bearer x"}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.SessionID != "thr_1" {
		t.Errorf("session %s", resp.SessionID)
	}
	want := `{"cwd":"/w/proj","config":{"features":{"cwd_relative_turn_diffs":false},` +
		`"mcp_servers":{"my_tools":{"args":["-x"],"command":"/bin/tools","env":{"K":"v"}},"web":{"http_headers":{"Authorization":"Bearer x"},"url":"http://127.0.0.1:9/mcp"}},` +
		`"projects":{"/w/proj":{"trust_level":"trusted"}}}}`
	if got := string(f.Calls("thread/start")[0]); got != want {
		t.Errorf("thread/start\n%s\nwant\n%s", got, want)
	}
	var ids []string
	for _, o := range resp.ConfigOptions {
		ids = append(ids, string(o.ID)+"/"+string(o.Category)+"="+string(o.Select.CurrentValue))
	}
	if got := strings.Join(ids, " "); got != "mode/mode=agent collaboration_mode/collaboration_mode=default model/model=fake-model-1 reasoning_effort/thought_level=medium" {
		t.Errorf("options %s", got)
	}
	if got := jsonOf(t, resp.ConfigOptions[2].Select.Options); got != `[{"value":"fake-model-1","name":"Fake One","description":"Fake One model"},{"value":"fake-model-2","name":"Fake Two","description":"Fake Two model"}]` {
		t.Errorf("models %s", got)
	}
	if got := jsonOf(t, resp.ConfigOptions[3].Select.Options); got != `[{"value":"low","name":"Low","description":"Quick"},{"value":"medium","name":"Medium","description":"Balanced"}]` {
		t.Errorf("efforts %s", got)
	}
	if m := resp.Modes; m.CurrentModeID != "agent" || len(m.AvailableModes) != 4 || m.AvailableModes[3].ID != "agent-full-access" {
		t.Errorf("modes %s", jsonOf(t, m))
	}
}

// Without a login its provider needs, Codex can't start a session: the
// client hears Authentication required, and no thread is started. An
// SSE MCP server is refused, as Codex takes none.
func TestNewSessionRefused(t *testing.T) {
	f := codex()
	f.On("account/read", appservertest.Reply(map[string]any{"account": nil, "requiresOpenaiAuth": true}))
	h := initialized(t, f)
	_, err := h.conn.NewSession(t.Context(), &acp.NewSessionRequest{Cwd: "/w/proj"})
	var e *acp.Error
	if !errors.As(err, &e) || e.Code != acp.ErrorCodeAuthenticationRequired {
		t.Errorf("new session: %v", err)
	}
	f.Codex()
	_, err = h.conn.NewSession(t.Context(), &acp.NewSessionRequest{Cwd: "/w/proj", MCPServers: []acp.MCPServer{{Type: "sse", SSE: &acp.MCPServerSSE{Name: "s", URL: "http://x"}}}})
	if !errors.As(err, &e) || e.Code != acp.ErrorCodeInvalidRequest {
		t.Errorf("SSE server: %v", err)
	}
	if n := len(f.Calls("thread/start")); n != 0 {
		t.Errorf("%d threads started", n)
	}
}

// Options are the session's: a mode, a model (whose effort stays if it
// has it), an effort it offers; anything else is refused. Close lets go
// of the thread; a second close is closed already.
func TestSetOptionsAndClose(t *testing.T) {
	f := codex()
	f.On("thread/settings/update", appservertest.Reply(map[string]any{}))
	h := initialized(t, f)
	sid := h.session()
	set := func(id, value string) (string, error) {
		resp, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: acp.SessionID(sid), ConfigID: acp.SessionConfigID(id),
			ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: acp.SessionConfigValueID(value)}})
		if err != nil {
			return "", err
		}
		var cur []string
		for _, o := range resp.ConfigOptions {
			cur = append(cur, string(o.Select.CurrentValue))
		}
		return strings.Join(cur, " "), nil
	}
	for _, step := range []struct{ id, value, want string }{
		{"mode", "read-only", "read-only default fake-model-1 medium"},
		{"model", "fake-model-2", "read-only default fake-model-2 medium"},
		{"reasoning_effort", "low", "read-only default fake-model-2 low"},
		{"collaboration_mode", "plan", "read-only plan fake-model-2 low"},
	} {
		if got, err := set(step.id, step.value); err != nil || got != step.want {
			t.Errorf("%s=%s: %s, %v; want %s", step.id, step.value, got, err, step.want)
		}
	}
	if got := string(f.Calls("thread/settings/update")[0]); got != `{"collaborationMode":{"mode":"plan","settings":{"model":"fake-model-2","reasoning_effort":"low","developer_instructions":null}},"threadId":"thr_1"}` {
		t.Errorf("settings %s", got)
	}
	for _, bad := range [][2]string{{"mode", "yolo"}, {"model", "nope"}, {"reasoning_effort", "max"}, {"color", "red"}} {
		if _, err := set(bad[0], bad[1]); err == nil {
			t.Errorf("%s=%s taken", bad[0], bad[1])
		}
	}
	if _, err := h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	if got := f.Calls("thread/unsubscribe"); len(got) != 1 || string(got[0]) != `{"threadId":"thr_1"}` {
		t.Errorf("unsubscribe %s", got)
	}
	if _, err := set("mode", "agent"); err == nil {
		t.Error("a closed session took an option")
	}
	if _, err := h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)}); err != nil {
		t.Errorf("a second close: %v", err)
	}
	if n := len(f.Calls("thread/unsubscribe")); n != 1 {
		t.Errorf("%d unsubscribes", n)
	}
}

// A mode set while Codex is asked to change the collaboration mode stays
// set: the collaboration mode's change doesn't write the old mode back.
func TestOptionSetDuringCollabChange(t *testing.T) {
	f := codex()
	release := make(chan struct{})
	f.On("thread/settings/update", func(json.RawMessage) (any, error) {
		<-release
		return map[string]any{}, nil
	})
	h := initialized(t, f)
	sid := h.session()
	done := make(chan []acp.SessionConfigOption, 1)
	go func() {
		resp, err := h.conn.SetSessionConfigOption(context.Background(), &acp.SetSessionConfigOptionRequest{SessionID: acp.SessionID(sid), ConfigID: optCollab,
			ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: "plan"}})
		if err != nil {
			t.Error(err)
			done <- nil
			return
		}
		done <- resp.ConfigOptions
	}()
	if _, err := f.Await(t.Context(), "thread/settings/update", 0); err != nil {
		close(release)
		t.Fatal(err)
	}
	_, err := h.conn.SetSessionMode(t.Context(), &acp.SetSessionModeRequest{SessionID: acp.SessionID(sid), ModeID: "read-only"})
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	var cur []string
	for _, o := range <-done {
		cur = append(cur, string(o.Select.CurrentValue))
	}
	if got := strings.Join(cur, " "); got != "read-only plan fake-model-1 medium" {
		t.Errorf("options %s", got)
	}
}

// When Codex exits, the agent does: the client's connection ends, and
// Serve says why.
func TestAppServerExit(t *testing.T) {
	f := codex()
	h := initialized(t, f)
	f.Exit()
	<-h.conn.Done()
	err := <-h.done
	h.done <- nil // for the harness's cleanup
	if err == nil || err.Error() != "codexacp: codex app-server exited" {
		t.Errorf("Serve: %v", err)
	}
}

// A session closed mid-turn interrupts its turn before it unsubscribes,
// so Codex doesn't go on working for no one; the prompt ends cancelled,
// as codex-acp ends it (as a run on Codex 0.163.0 showed).
func TestCloseMidTurn(t *testing.T) {
	f := codex()
	f.On("turn/start", appservertest.Reply(map[string]any{"turn": appservertest.TurnOf("turn_1", "inProgress")}))
	f.On("turn/interrupt", appservertest.Reply(map[string]any{}))
	f.On("thread/unsubscribe", appservertest.Reply(map[string]any{"status": "unsubscribed"}))
	h := initialized(t, f)
	sid := h.session()
	type result struct {
		resp *acp.PromptResponse
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := h.conn.Prompt(context.Background(), &acp.PromptRequest{SessionID: acp.SessionID(sid), Prompt: []acp.ContentBlock{textBlock("go")}})
		done <- result{resp, err}
	}()
	if _, err := f.Await(t.Context(), "turn/start", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := h.conn.CloseSession(t.Context(), &acp.CloseSessionRequest{SessionID: acp.SessionID(sid)}); err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, c := range f.All() {
		if c.Method == "turn/interrupt" || c.Method == "thread/unsubscribe" {
			order = append(order, c.Method+" "+string(c.Params))
		}
	}
	if got := strings.Join(order, ", "); got != `turn/interrupt {"threadId":"thr_1","turnId":"turn_1"}, thread/unsubscribe {"threadId":"thr_1"}` {
		t.Errorf("sent %s", got)
	}
	if r := <-done; r.err != nil || r.resp.StopReason != acp.StopReasonCancelled {
		t.Errorf("the prompt of a closed session ended %v, %v", r.resp, r.err)
	}
}

// A Spawner whose Proc has no Kill or Said still serves, stops and sees
// the app-server exit.
func TestSpawnerWithoutKillOrSaid(t *testing.T) {
	for _, exit := range []bool{false, true} {
		f := codex()
		spawn := func(s appserver.Spec) (appserver.Proc, error) {
			p, err := f.Spawn(s)
			p.Kill, p.Said = nil, nil
			return p, err
		}
		h := initialized(t, f, func(cfg *Config) { cfg.Spawn = spawn })
		h.session()
		if exit {
			f.Exit()
			<-h.conn.Done()
			if err := <-h.done; err == nil {
				t.Error("Serve didn't say the app-server exited")
			}
			h.done <- nil // for the harness's cleanup
		}
	}
}

// Under a provider other than Codex's own whose models Codex doesn't
// know, model/list asked for that provider still names OpenAI's models,
// which it doesn't serve: the session offers the model the config names,
// and the thread's own when it is another, so a thread left on a model
// the provider lacks can go back. A model/list that fails does the same.
func TestOtherProviderOffersTheConfigsModel(t *testing.T) {
	const own = "accounts/vendor/models/own-1"
	for _, tc := range []struct {
		name string
		list appservertest.Handler
	}{
		{"OpenAI's list", appservertest.Reply(appservertest.Models())},
		{"no list", appservertest.Fail(-32600, "unknown provider", nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := codex()
			f.On("model/list", tc.list)
			f.On("thread/settings/update", appservertest.Reply(map[string]any{}))
			h, resp := otherProvider(t, f, "vendor", "gpt-9-left", own)
			if got, want := modelOptions(resp.ConfigOptions), "current=gpt-9-left gpt-9-left=9 Left "+own+"=own-1"; got != want {
				t.Errorf("models %q, want %q", got, want)
			}
			set, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: resp.SessionID, ConfigID: optModel,
				ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: own}})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := modelOptions(set.ConfigOptions), "current="+own+" "+own+"=own-1"; got != want {
				t.Errorf("after the change, models %q, want %q", got, want)
			}
			if got := listCalls(f); got != `{"modelProvider":"vendor"}` {
				t.Errorf("model/list %s, want the session's provider", got)
			}
			if got := string(f.Calls("config/read")[0]); !strings.Contains(got, `"/w/proj"`) {
				t.Errorf("config/read %s, want the session's folder", got)
			}
		})
	}
}

// Under a provider whose models Codex knows (from a model catalog, or
// listed by the provider), model/list asked for that provider names
// them, the configured one among them: the session offers them all as
// it does OpenAI's, with their efforts, and another can be picked. The
// list is asked for the session's provider, since one that isn't the
// config's default is otherwise answered with the default's models, and
// it is followed page by page.
func TestOtherProviderOffersItsListedModels(t *testing.T) {
	for _, paged := range []bool{false, true} {
		t.Run(map[bool]string{false: "one page", true: "paged"}[paged], func(t *testing.T) {
			f := codex()
			f.On("model/list", bakeryModels(paged))
			f.On("thread/settings/update", appservertest.Reply(map[string]any{}))
			h, resp := otherProvider(t, f, "bakery", "bakery-large", "bakery-large")
			if got, want := modelOptions(resp.ConfigOptions), "current=bakery-large bakery-large=Bakery Large garden-mini=Garden Mini"; got != want {
				t.Errorf("models %q, want %q", got, want)
			}
			if got, want := effortOptions(resp.ConfigOptions), "current=medium low medium high"; got != want {
				t.Errorf("efforts %q, want %q", got, want)
			}
			want := `{"modelProvider":"bakery"}`
			if paged {
				want += ` {"cursor":"p2","modelProvider":"bakery"}`
			}
			if got := listCalls(f); got != want {
				t.Errorf("model/list %s, want %s", got, want)
			}
			set, err := h.conn.SetSessionConfigOption(t.Context(), &acp.SetSessionConfigOptionRequest{SessionID: resp.SessionID, ConfigID: optModel,
				ValueID: &acp.SetSessionConfigOptionRequestValueID{Value: "garden-mini"}})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := modelOptions(set.ConfigOptions), "current=garden-mini bakery-large=Bakery Large garden-mini=Garden Mini"; got != want {
				t.Errorf("after the change, models %q, want %q", got, want)
			}
			if got, want := effortOptions(set.ConfigOptions), "current=low low"; got != want {
				t.Errorf("after the change, efforts %q, want %q", got, want)
			}
		})
	}
}

// Under Codex's own provider, model/list is asked for the app-server's
// default provider's models, page by page, as it always was.
func TestOpenAIModelsListed(t *testing.T) {
	f := codex()
	page := appservertest.Models()
	data := page["data"].([]any)
	f.On("model/list", func(params json.RawMessage) (any, error) {
		if strings.Contains(string(params), `"p2"`) {
			return map[string]any{"data": data[1:], "nextCursor": nil}, nil
		}
		return map[string]any{"data": data[:1], "nextCursor": "p2"}, nil
	})
	h := initialized(t, f)
	resp, err := h.conn.NewSession(t.Context(), &acp.NewSessionRequest{Cwd: "/w/proj", MCPServers: []acp.MCPServer{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := modelOptions(resp.ConfigOptions), "current="+appservertest.Model+" "+appservertest.Model+"=Fake One "+appservertest.Model2+"=Fake Two"; got != want {
		t.Errorf("models %q, want %q", got, want)
	}
	if got, want := listCalls(f), `{} {"cursor":"p2"}`; got != want {
		t.Errorf("model/list %s, want %s", got, want)
	}
	if n := len(f.Calls("config/read")); n != 0 {
		t.Errorf("config/read called %d times", n)
	}
}

// otherProvider opens a session in /w/proj whose thread is on provider
// and model, with the config naming configured.
func otherProvider(t *testing.T, f *appservertest.Fake, provider, model, configured string) (*harness, *acp.NewSessionResponse) {
	t.Helper()
	f.On("thread/start", func(json.RawMessage) (any, error) {
		opened := appservertest.Opened(appservertest.Thread("thr_1", "/w/proj"))
		opened["modelProvider"], opened["model"] = provider, model
		return opened, nil
	})
	f.On("config/read", appservertest.Reply(map[string]any{"config": map[string]any{"model": configured, "model_provider": provider}}))
	h := initialized(t, f)
	resp, err := h.conn.NewSession(t.Context(), &acp.NewSessionRequest{Cwd: "/w/proj", MCPServers: []acp.MCPServer{}})
	if err != nil {
		t.Fatal(err)
	}
	return h, resp
}

// bakeryModels answers model/list as Codex does with a model catalog for
// the provider "bakery" that isn't the config's default: its models when
// asked for that provider, on two pages when paged, and OpenAI's (the
// fake's) when not.
func bakeryModels(paged bool) appservertest.Handler {
	efforts := func(levels ...string) []map[string]any {
		var out []map[string]any
		for _, l := range levels {
			out = append(out, map[string]any{"reasoningEffort": l, "description": l})
		}
		return out
	}
	large := map[string]any{"id": "bakery-large", "model": "bakery-large", "displayName": "Bakery Large", "description": "", "hidden": false,
		"supportedReasoningEfforts": efforts("low", "medium", "high"), "defaultReasoningEffort": "medium", "isDefault": true}
	mini := map[string]any{"id": "garden-mini", "model": "garden-mini", "displayName": "Garden Mini", "description": "", "hidden": false,
		"supportedReasoningEfforts": efforts("low"), "defaultReasoningEffort": "low", "isDefault": false}
	return func(params json.RawMessage) (any, error) {
		var p struct {
			Cursor        string `json:"cursor"`
			ModelProvider string `json:"modelProvider"`
		}
		_ = json.Unmarshal(params, &p)
		switch {
		case p.ModelProvider != "bakery":
			return appservertest.Models(), nil
		case !paged:
			return map[string]any{"data": []any{large, mini}, "nextCursor": nil}, nil
		case p.Cursor == "p2":
			return map[string]any{"data": []any{mini}, "nextCursor": nil}, nil
		default:
			return map[string]any{"data": []any{large}, "nextCursor": "p2"}, nil
		}
	}
}

// listCalls is every model/list call's params, in order.
func listCalls(f *appservertest.Fake) string {
	var out []string
	for _, c := range f.Calls("model/list") {
		out = append(out, string(c))
	}
	return strings.Join(out, " ")
}

// modelOptions is the model option: its current value and each choice.
func modelOptions(opts []acp.SessionConfigOption) string {
	return selectValues(opts, optModel, true)
}

// effortOptions is the reasoning effort option: its current value and
// each choice, or "" when there is none.
func effortOptions(opts []acp.SessionConfigOption) string {
	return selectValues(opts, optEffort, false)
}

func selectValues(opts []acp.SessionConfigOption, id string, named bool) string {
	var out []string
	for _, o := range opts {
		if string(o.ID) != id {
			continue
		}
		out = append(out, "current="+string(o.Select.CurrentValue))
		for _, m := range o.Select.Options.Ungrouped {
			if named {
				out = append(out, string(m.Value)+"="+m.Name)
			} else {
				out = append(out, string(m.Value))
			}
		}
	}
	return strings.Join(out, " ")
}
