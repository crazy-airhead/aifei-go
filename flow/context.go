package flow

import "github.com/crazy-airhead/aifei-go/dami"

// Context is the per-instance flow context: the variable domain, trace, stop/
// interrupt control, and the event bus. It is the Go equivalent of Java's
// FlowContext. Build one with NewContext; recover from a snapshot with
// ContextFromJSON (see context_impl.go).
type Context interface {
	// InstanceID returns the flow instance id (read from the "instanceId" var).
	InstanceID() string

	// Data returns the shared variable domain (mutable map).
	Data() map[string]any

	// SerData returns the variable domain minus non-serializable entries
	// (context self-ref, Exchanger) — the JSON-safe view for persistence/
	// display. Java serData() counterpart.
	SerData() map[string]any

	// Vars returns the shared variable domain (mutable map).
	//
	// Deprecated: renamed to Data (Java 4.0.0 vars→data); kept as an alias
	// until the next major version.
	Vars() map[string]any

	// Put sets a variable (no-op for nil values); returns ctx for chaining.
	Put(key string, value any) Context
	// PutIfAbsent sets a variable only if absent.
	PutIfAbsent(key string, value any) Context
	// Get reads a variable (nil if absent).
	Get(key string) any
	// GetAs reads a variable (untyped convenience; Java getAs<T>).
	//
	// Deprecated: GetAs returns any and needs a caller-side type assertion —
	// a stand-in for Java's getAs<T> that Go could not express when interface
	// methods were still barred from type parameters (they still are). Use
	// the package-level flow.GetAs[T](ctx, key), which reads typed.
	GetAs(key string) any
	// GetOrDefault reads a variable, or def when absent.
	GetOrDefault(key string, def any) any
	// ContainsKey reports whether the key exists.
	ContainsKey(key string) bool
	// Remove removes a variable.
	Remove(key string)

	// With runs fn with key temporarily set to value, restoring the prior value
	// afterwards (removing it if it was absent).
	With(key string, value any, fn func() error) error

	// Stop stops the whole flow; IsStopped reports whether it was stopped.
	Stop()
	IsStopped() bool
	// Interrupt interrupts only the current branch.
	Interrupt()

	// Trace returns the trace; EnableTrace toggles tracing (on by default).
	Trace() *Trace
	EnableTrace(enable bool) Context
	// LastRecord / LastNodeID return the root graph's last-executed node info.
	LastRecord() *NodeRecord
	LastNodeID() string

	// EventBus returns the instance event bus (built on dami).
	EventBus() *dami.Bus

	// ToJSON serializes the context (data + stopped + trace) for snapshot
	// persistence; ContextFromJSON reverses it (and still reads legacy
	// snapshots whose domain was written under the "vars" key).
	ToJSON() string

	// ToJSONData serializes arbitrary data with the snapshot encoder:
	// map entries holding non-serializable values (Exchanger, Context) are
	// skipped. Java toJson(Object data) counterpart — pure serialization,
	// touches no context state.
	ToJSONData(data any) string
}
