package pitr

import (
	"strings"
	"testing"

	"github.com/r314tive/pgdrill/internal/model"
)

func TestTimestampStop(t *testing.T) {
	const prefix = "pgdrill[193:startup] LOG:  "
	const first = prefix + "recovery stopping before commit of transaction 742, time 2026-12-25 01:00:00.000001+00"
	const final = prefix + "pausing at the end of recovery"
	const pair = first + "\n" + final
	const manual = prefix + "recovery has paused"
	equal := strings.Replace(pair, ".000001", "", 1)
	key := "sha256:" + strings.Repeat("a", 64)
	yes, no := true, false
	for _, tc := range []struct {
		name, log string
		inclusive *bool
		want      bool
	}{
		{"commit", pair, nil, true},
		{"abort", strings.Replace(pair, "commit", "abort", 1), &yes, true},
		{"equal inclusive", equal, &yes, false},
		{"equal default", equal, nil, false},
		{"equal exclusive", equal, &no, true},
		{"before", strings.Replace(pair, "01:00:00", "00:59:59", 1), &no, false},
		{"manual", manual, nil, false},
		{"early pause then target", manual + "\n" + pair, nil, false},
		{"stop only", first, nil, false},
		{"pause only", final, nil, false},
		{"out of order", final + "\n" + first, nil, false},
		{"duplicate", pair + "\n" + pair, nil, false},
		{"duplicate pause", pair + "\n" + final, nil, false},
		{"different startup", strings.Replace(pair, "193", "194", 1), nil, false},
		{"different backend", strings.ReplaceAll(pair, "startup", "client backend"), nil, false},
		{"malformed date", strings.Replace(pair, "12-25", "13-25", 1), nil, false},
		{"wrong stop", strings.Replace(pair, "before", "after", 1), nil, false},
		{"invalid xid", strings.Replace(pair, "742", "4294967296", 1), nil, false},
		{"invalid pid", strings.ReplaceAll(pair, "193", "2147483648"), nil, false},
		{"oversize line", strings.Repeat("x", 70000) + "\n" + pair, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-12-25T06:00:00+05:00", Inclusive: tc.inclusive}
			got, err := Observe(strings.NewReader("unrelated log\n"+tc.log+"\n"), key, target)
			if (err == nil) != tc.want {
				t.Fatalf("stop=%+v err=%v", got, err)
			}
			if tc.want {
				if got.Operation != key || got.Events != tc.log || got.Validate(target) != nil {
					t.Fatalf("bad retained stop: %+v", got)
				}
				got.Events += "\nunrelated log"
				if got.Validate(target) == nil {
					t.Fatal("extra log retained")
				}
			}
		})
	}
}

func TestRejectInvalidSource(t *testing.T) {
	key := "sha256:" + strings.Repeat("a", 64)
	target := model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "2026-12-25T01:00:00Z"}
	for _, tc := range []struct {
		key    string
		target model.RecoveryTarget
		log    string
	}{
		{"bad", target, ""}, {key, model.RecoveryTarget{}, ""}, {key, model.RecoveryTarget{Type: model.RecoveryTargetTimestamp, Value: "bad"}, ""},
		{key, target, strings.Repeat(strings.Repeat("x", 1023)+"\n", MaxLogBytes/1024+1)},
	} {
		if _, err := Observe(strings.NewReader(tc.log), tc.key, tc.target); err == nil {
			t.Fatal("invalid source accepted")
		}
	}
}
