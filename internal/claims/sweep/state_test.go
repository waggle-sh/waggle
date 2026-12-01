// SPDX-License-Identifier: Apache-2.0

package sweep

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestStateGoldenAndRoundTrip(t *testing.T) {
	st := State{At: t0, OIDs: map[string]string{"gh-2": oidFor("b"), "bl-a-1": oidFor("a")}}
	got, err := st.Render()
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("{\"v\":1,\"at\":\"2026-12-01T12:00:00Z\",\"oids\":{\"bl-a-1\":%q,\"gh-2\":%q}}\n", oidFor("a"), oidFor("b"))
	if string(got) != want {
		t.Fatalf("Render = %q, want %q", got, want)
	}
	back, err := ParseState(got, t0)
	if err != nil || !back.At.Equal(t0) || len(back.OIDs) != 2 || back.OIDs["gh-2"] != oidFor("b") {
		t.Fatalf("round trip: %+v %v", back, err)
	}
}

func TestParseStateDamaged(t *testing.T) {
	ok := fmt.Sprintf(`{"v":1,"at":"2026-12-01T12:00:00Z","oids":{"bl-a-1":%q}}`, oidFor("a"))
	entry := func(k, v string) string {
		return fmt.Sprintf(`{"v":1,"at":"2026-12-01T12:00:00Z","oids":{%q:%q}}`, k, v)
	}
	many := make([]string, MaxStateOIDs+1)
	for i := range many {
		many[i] = fmt.Sprintf("%q:%q", fmt.Sprintf("bl-k-%d", i), oidFor("x"))
	}
	cases := map[string]string{
		"empty":       "",
		"not json":    "hello",
		"two values":  ok + "\n" + ok,
		"too big":     ok + strings.Repeat(" ", 70000),
		"too many":    `{"v":1,"at":"2026-12-01T12:00:00Z","oids":{` + strings.Join(many, ",") + `}}`,
		"upper oid":   entry("bl-a-1", strings.ToUpper(oidFor("a"))),
		"hive key":    entry("ticket-9", oidFor("a")),
		"bad key":     entry("Bad Key", oidFor("a")),
		"short oid":   entry("bl-a-1", "abc"),
		"future":      fmt.Sprintf(`{"v":1,"at":%q,"oids":{}}`, t0.Add(24*time.Hour).Format(stateTime)),
		"version":     `{"v":2,"at":"2026-12-01T12:00:00Z","oids":{}}`,
		"extra field": `{"v":1,"at":"2026-12-01T12:00:00Z","oids":{},"x":1}`,
	}
	for name, in := range cases {
		if _, err := ParseState([]byte(in), t0); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	edge := fmt.Sprintf(`{"v":1,"at":%q,"oids":{}}`, t0.Add(10*time.Minute).Format(stateTime))
	if _, err := ParseState([]byte(edge), t0); err != nil {
		t.Errorf("at equal to now plus grace: %v", err)
	}
	if _, err := ParseState([]byte(ok), t0); err != nil {
		t.Errorf("good state: %v", err)
	}
}
