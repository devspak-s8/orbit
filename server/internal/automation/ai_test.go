package automation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/orbit-org/orbit/server/internal/config"
)

// mockLLM stands in for an OpenAI-compatible chat-completions API.
type mockLLM struct {
	mu       sync.Mutex
	requests []map[string]any
	response string
}

func (m *mockLLM) handler(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	m.mu.Lock()
	m.requests = append(m.requests, body)
	resp := m.response
	m.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"model": body["model"],
		"choices": []map[string]any{
			{"message": map[string]any{"role": "assistant", "content": resp}},
		},
		"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 5},
	})
}

func llmRunner(t *testing.T, baseURL string) *Runner {
	t.Helper()
	return NewRunner(nil, config.SMTPConfig{}, config.LLMConfig{
		BaseURL: baseURL,
		APIKey:  "sk-test",
		Model:   "test-model",
	}, nil)
}

func TestAINodeValidation(t *testing.T) {
	base := Definition{
		Trigger: Trigger{Type: "manual"},
		Nodes: []Node{
			{ID: "a", Type: "ai", Config: NodeConfig{Prompt: "summarize: {{payload.text}}"}},
		},
		Edges: []Edge{{From: "trigger", To: "a"}},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid ai node rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Definition)
	}{
		{"missing prompt", func(d *Definition) { d.Nodes[0].Config.Prompt = "" }},
		{"maxTokens too high", func(d *Definition) { d.Nodes[0].Config.MaxTokens = 9999 }},
		{"temperature too high", func(d *Definition) {
			bad := 2.5
			d.Nodes[0].Config.Temperature = &bad
		}},
	}
	for _, tc := range cases {
		d := base
		d.Nodes = append([]Node(nil), base.Nodes...)
		tc.mutate(&d)
		if err := d.Validate(); err == nil {
			t.Errorf("%s: invalid ai node accepted", tc.name)
		}
	}

	// Temperature in range passes.
	d := base
	d.Nodes = append([]Node(nil), base.Nodes...)
	ok := 0.3
	d.Nodes[0].Config.Temperature = &ok
	if err := d.Validate(); err != nil {
		t.Errorf("valid temperature rejected: %v", err)
	}
}

func TestExecLLMAgainstMockProvider(t *testing.T) {
	mock := &mockLLM{response: "Summary: the deploy went fine."}
	srv := httptest.NewServer(http.HandlerFunc(mock.handler))
	defer srv.Close()

	node := Node{ID: "summarize", Type: "ai", Config: NodeConfig{
		Prompt: "Summarize this comment: {{payload.text}}",
	}}
	sc := newStepContext(map[string]any{"text": "we shipped v1.4.0 and everything is green"})
	out, err := llmRunner(t, srv.URL).execLLM(context.Background(), node, sc)
	if err != nil {
		t.Fatalf("execLLM: %v", err)
	}
	if out["response"] != "Summary: the deploy went fine." {
		t.Errorf("response = %v", out["response"])
	}

	// The request carried the substituted prompt, model, and auth.
	mock.mu.Lock()
	req := mock.requests[0]
	mock.mu.Unlock()
	if req["model"] != "test-model" {
		t.Errorf("model = %v, want the server default", req["model"])
	}
	messages := req["messages"].([]any)
	msg := messages[0].(map[string]any)
	if msg["content"] != "Summarize this comment: we shipped v1.4.0 and everything is green" {
		t.Errorf("prompt = %v, want the substituted payload", msg["content"])
	}
}

func TestExecLLMRequiresConfiguration(t *testing.T) {
	r := NewRunner(nil, config.SMTPConfig{}, config.LLMConfig{}, nil) // no API key
	node := Node{ID: "a", Type: "ai", Config: NodeConfig{Prompt: "hi"}}
	_, err := r.execLLM(context.Background(), node, newStepContext(nil))
	if err == nil || err.Error() != "AI is not configured on this server: set ORBIT_LLM_API_KEY (see README)" {
		t.Fatalf("unconfigured error = %v, want the clear message", err)
	}

	// Configured key but no model anywhere is also a clear error.
	r2 := llmRunner(t, "http://127.0.0.1:1")
	r2.llm.Model = ""
	node2 := Node{ID: "a", Type: "ai", Config: NodeConfig{Prompt: "hi"}}
	_, err = r2.execLLM(context.Background(), node2, newStepContext(nil))
	if err == nil || err.Error() != "ai node needs a model: set it on the node or via ORBIT_LLM_MODEL" {
		t.Fatalf("missing model error = %v", err)
	}
}

// The money test: the AI response feeds a downstream node, and a branch
// can route on it — end to end through the real runner.
func TestAIOutputFeedsDownstreamNodes(t *testing.T) {
	env := setup(t)
	defer env.cleanup()
	ctx := context.Background()

	mock := &mockLLM{response: "URGENT: the payment provider is down"}
	srv := httptest.NewServer(http.HandlerFunc(mock.handler))
	defer srv.Close()
	healing := NewRunner(env.runner.pool, config.SMTPConfig{}, config.LLMConfig{
		BaseURL: srv.URL, APIKey: "sk-test", Model: "test-model",
	}, nil)

	temp := 0.2
	def := Definition{
		Trigger: Trigger{Type: "manual"},
		Nodes: []Node{
			{ID: "triage", Type: "ai", Config: NodeConfig{
				Prompt:      "Classify this incident in one line: {{payload.incident}}",
				Temperature: &temp,
			}},
			{ID: "gate", Type: "branch", Config: NodeConfig{Condition: &Condition{
				Field: "{{triage.response}}", Op: "contains", Value: "URGENT",
			}}},
			{ID: "page", Type: "log", Config: NodeConfig{Message: "PAGED: {{triage.response}}"}},
			{ID: "note", Type: "log", Config: NodeConfig{Message: "filed quietly"}},
		},
		Edges: []Edge{
			{From: "trigger", To: "triage"},
			{From: "triage", To: "gate"},
			{From: "gate", To: "page", Label: "yes"},
			{From: "gate", To: "note", Label: "no"},
		},
	}
	wf, err := env.svc.Create(ctx, env.userID, env.wsID, "AI triage", def)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := env.svc.Validate(ctx, env.userID, env.wsID, wf.ID); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	// Enqueue with the incident text and run through the real runner.
	wfFull, err := env.svc.Get(ctx, env.userID, env.wsID, wf.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if _, err := env.svc.enqueueWithPayload(ctx, wfFull, map[string]any{"incident": "stripe returned 502 on every charge"}); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	for i := 0; i < 50; i++ {
		ran, err := healing.ProcessNext(ctx)
		if err != nil {
			t.Fatalf("ProcessNext: %v", err)
		}
		if !ran {
			break
		}
	}

	runs, err := env.svc.ListRuns(ctx, env.userID, env.wsID, wf.ID, 10, "")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	_, steps, err := env.svc.GetRun(ctx, env.userID, env.wsID, wf.ID, runs[0].ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	byNode := map[string]Step{}
	for _, st := range steps {
		byNode[st.NodeID] = st
	}
	if runs[0].Status != "completed" {
		t.Fatalf("run status = %q (error %q)", runs[0].Status, runs[0].Error)
	}
	// The AI step recorded the response and usage.
	if byNode["triage"].Output["response"] != "URGENT: the payment provider is down" {
		t.Errorf("triage output = %v", byNode["triage"].Output)
	}
	// The branch routed on the AI's answer.
	if byNode["gate"].Output["taken"] != "yes" {
		t.Errorf("gate taken = %v, want yes (branch on AI output)", byNode["gate"].Output["taken"])
	}
	// The downstream node substituted the AI's response into its message.
	if byNode["page"].Output["message"] != "PAGED: URGENT: the payment provider is down" {
		t.Errorf("page message = %v, want the AI response chained in", byNode["page"].Output["message"])
	}
	if byNode["note"].Status != "skipped" {
		t.Errorf("note = %v, want skipped", byNode["note"].Status)
	}
}

// Dry-runs record the prompt and never call the provider.
func TestAIDryRun(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	}))
	defer srv.Close()

	def := &Definition{
		Trigger: Trigger{Type: "manual"},
		Nodes: []Node{
			{ID: "a", Type: "ai", Config: NodeConfig{Prompt: "Summarize: {{payload.text}}"}},
			{ID: "b", Type: "log", Config: NodeConfig{Message: "got {{a.response}}"}},
		},
		Edges: []Edge{{From: "trigger", To: "a"}, {From: "a", To: "b"}},
	}
	sim := Simulate(def, map[string]any{"text": "all systems green"})
	if called {
		t.Fatal("dry-run contacted the model API")
	}
	byID := map[string]SimNode{}
	for _, n := range sim.Nodes {
		byID[n.NodeID] = n
	}
	if byID["a"].Status != "completed" || byID["a"].Output["prompt"] != "Summarize: all systems green" {
		t.Errorf("ai sim node = %+v", byID["a"])
	}
	// Downstream substitution of the unknown response is empty, not an error.
	if byID["b"].Output["message"] != "got " {
		t.Errorf("downstream message = %q, want empty response substitution", byID["b"].Output["message"])
	}

	// Assertions can check the prompt that would have been sent.
	res := EvaluateAssertions(sim, []Assertion{
		{NodeID: "a", Property: "status", Op: "==", Value: "completed"},
		{NodeID: "a", Property: "prompt", Op: "contains", Value: "all systems"},
	})
	for _, r := range res {
		if !r.Passed {
			t.Errorf("assertion failed: %+v", r)
		}
	}
}
