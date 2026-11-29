// The substitution scope of one run: the trigger payload plus the output
// of every completed step. {{payload.*}} keeps addressing the trigger as
// it always has; {{<nodeId>.<key>}} addresses what an earlier step
// produced — the capability that lets an AI node's answer feed the next
// node, or an HTTP response drive a branch.
package automation

// stepContext is the token-resolution scope for a run (or a dry-run).
type stepContext struct {
	trigger map[string]any
	outputs map[string]map[string]any
}

func newStepContext(trigger map[string]any) *stepContext {
	if trigger == nil {
		trigger = map[string]any{}
	}
	return &stepContext{
		trigger: trigger,
		outputs: map[string]map[string]any{},
	}
}

// set records a completed step's output for {{nodeId.key}} lookups.
func (sc *stepContext) set(nodeID string, out map[string]any) {
	if out == nil {
		return
	}
	sc.outputs[nodeID] = out
}

// lookup resolves one token name. "payload" addresses the trigger; any
// other name addresses a completed step by node ID.
func (sc *stepContext) lookup(name, key string) (any, bool) {
	if name == "payload" {
		v, ok := sc.trigger[key]
		return v, ok
	}
	if out, ok := sc.outputs[name]; ok {
		v, ok := out[key]
		return v, ok
	}
	return nil, false
}
