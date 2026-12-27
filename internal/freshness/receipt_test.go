package freshness

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const receiptJSON = `{"schema_version":"pgdrill.marker/v1","system_identifier":"7723727626518241322","database":"orders","token":"e61b3350-41fb-46d4-b0f0-05bd8a61b32e","marked_at":"2026-07-20T01:02:03.123400Z"}`

func TestReceiptRoundTrip(t *testing.T) {
	r, err := Parse([]byte(receiptJSON + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	if r.MarkedAt != time.Date(2026, 7, 20, 1, 2, 3, 123400000, time.UTC) {
		t.Fatalf("marked_at = %v", r.MarkedAt)
	}
	encoded, err := json.Marshal(r)
	if err != nil || string(encoded) != receiptJSON {
		t.Fatalf("receipt = %s, %v", encoded, err)
	}
	var decoded Receipt
	if err := json.Unmarshal(encoded, &decoded); err != nil || decoded != r {
		t.Fatalf("round trip: %#v, %v", decoded, err)
	}
}

func TestRejectInvalidReceipt(t *testing.T) {
	for _, tc := range []struct{ name, old, replacement string }{
		{"duplicate", `"database":`, `"database":"other","database":`},
		{"escaped duplicate", `"database":`, `"dat\u0061base":"other","database":`},
		{"alias", `"database"`, `"Database"`},
		{"unknown", `{`, `{"issuer":true,`},
		{"extra value", `}`, `} {}`},
		{"version", "marker/v1", "marker/v2"},
		{"empty database", "orders", ""},
		{"nul", "orders", `bad\u0000name`},
		{"overlength", "orders", strings.Repeat("ø", 32)},
		{"missing token", `"token":"e61b3350-41fb-46d4-b0f0-05bd8a61b32e",`, ""},
		{"null token", `"e61b3350-41fb-46d4-b0f0-05bd8a61b32e"`, "null"},
		{"wrong version", "-46d4-", "-16d4-"},
		{"wrong variant", "-b0f0-", "-70f0-"},
		{"uppercase", "e61b", "E61B"},
		{"zero identifier", "7723727626518241322", "0"},
		{"leading zero", "7723727626518241322", "0123"},
		{"overflow", "7723727626518241322", "18446744073709551616"},
		{"identifier number", `"7723727626518241322"`, `7723727626518241322`},
		{"impossible date", "07-20", "02-30"},
		{"year zero", "2026-", "0000-"},
		{"comma", ".123400", ",123400"},
		{"submicrosecond", ".123400", ".1234001"},
		{"subnanosecond", ".123400", ".1234000001"},
		{"too short", ".123400", ".1234"},
		{"offset", ".123400Z", ".123400+00:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(strings.Replace(receiptJSON, tc.old, tc.replacement, 1))
			if _, err := Parse(raw); err == nil {
				t.Fatalf("accepted %s", raw)
			}
			var r Receipt
			if err := json.Unmarshal(raw, &r); err == nil {
				t.Fatal("unmarshal accepted invalid receipt")
			}
		})
	}
}

func TestReceiptValidateDirectValues(t *testing.T) {
	r, err := Parse([]byte(receiptJSON))
	if err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []time.Time{{}, r.MarkedAt.Add(time.Nanosecond), r.MarkedAt.In(time.FixedZone("other", 3600))} {
		r.MarkedAt = stamp
		if _, err := json.Marshal(r); err == nil {
			t.Fatalf("accepted %v", stamp)
		}
	}
}
