package flow_test

// 上游同步落地（2026-12-02 累计文档建议 #9/#10）：
//   - Context API 演进：Data()/SerData() 新增（Java 4.0.0 vars→data，Vars 保留为弃用别名）
//   - FlowContext.toJson：ToJSONData(data) 任意数据序列化 + 快照域 key 对齐 "data"（兼容旧 "vars"）

import (
	"encoding/json"
	"strings"
	"testing"

	flow "github.com/crazy-airhead/aifei-go/flow"
)

func TestDataAndSerData(t *testing.T) {
	ctx := flow.NewContext("d1")
	ctx.Put("name", "n1").Put("n", 42)

	// Data is the canonical accessor and returns the mutable domain.
	if ctx.Data()["name"] != "n1" {
		t.Fatal("Data should expose the domain")
	}
	ctx.Data()["direct"] = true // mutate through the map
	if ctx.Get("direct") != true {
		t.Fatal("mutations via Data must be visible to Get")
	}

	// Vars stays as a deprecated alias over the same map.
	if ctx.Vars()["direct"] != true {
		t.Fatal("Vars alias should see the same domain")
	}

	// SerData excludes the context self-ref and non-serializable values.
	ex := flow.NewExchanger(nil, nil, nil, ctx, 0)
	ctx.Put("ex", ex)
	sd := ctx.SerData()
	if _, ok := sd["context"]; ok {
		t.Fatal("SerData must drop the context self-ref")
	}
	if _, ok := sd["ex"]; ok {
		t.Fatal("SerData must drop non-serializable values")
	}
	if sd["name"] != "n1" || sd["n"] != 42 {
		t.Fatalf("SerData should keep serializable entries, got %v", sd)
	}
}

func TestToJSONDataKey(t *testing.T) {
	ctx := flow.NewContext("snap-data")
	ctx.Put("k", "v")

	snapshot := ctx.ToJSON()
	if !strings.Contains(snapshot, `"data"`) {
		t.Fatalf("snapshot should carry the domain under \"data\": %s", snapshot)
	}
	if strings.Contains(snapshot, `"vars"`) {
		t.Fatalf("snapshot should no longer use the legacy \"vars\" key: %s", snapshot)
	}

	ctx2, err := flow.ContextFromJSON(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if ctx2.Get("k") != "v" {
		t.Fatalf("round-trip lost the domain: %v", ctx2.Data())
	}
	if ctx2.InstanceID() != "snap-data" {
		t.Fatalf("round-trip lost instanceId, got %q", ctx2.InstanceID())
	}

	// Legacy snapshots (pre-rename) keep loading.
	legacy := `{"stopped":true,"vars":{"k":"old"},"trace":null}`
	ctx3, err := flow.ContextFromJSON(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if ctx3.Get("k") != "old" {
		t.Fatalf("legacy vars snapshot should load, got %v", ctx3.Data())
	}
	if !ctx3.IsStopped() {
		t.Fatal("legacy snapshot should restore stopped")
	}
}

func TestToJSONData(t *testing.T) {
	ctx := flow.NewContext()

	// Plain values pass through.
	if got := ctx.ToJSONData(map[string]any{"a": 1, "b": "x"}); got != `{"a":1,"b":"x"}` {
		t.Fatalf("plain map serialization mismatch: %s", got)
	}

	// Map entries holding non-serializable values are skipped.
	ex := flow.NewExchanger(nil, nil, nil, ctx, 0)
	got := ctx.ToJSONData(map[string]any{"ok": 1, "ex": ex, "self": ctx})
	var m map[string]any
	if err := json.Unmarshal([]byte(got), &m); err != nil {
		t.Fatalf("ToJSONData output is not JSON: %s", got)
	}
	if len(m) != 1 || m["ok"] != float64(1) {
		t.Fatalf("expected only the serializable entry to survive, got %v", m)
	}

	// Non-map values pass through untouched.
	if got := ctx.ToJSONData([]int{1, 2, 3}); got != "[1,2,3]" {
		t.Fatalf("slice serialization mismatch: %s", got)
	}
}
