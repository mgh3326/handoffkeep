package store

import (
	"encoding/json"
	"testing"
)

func TestMilestonePatchJSON(t *testing.T) {
	for _, tc := range []struct {
		data  string
		valid bool
	}{
		{`{"name":"new"}`, true},
		{`{"description":""}`, true},
		{`{"sort_order":0}`, true},
		{`{"unknown":1}`, false},
		// The removed fields are unknown now: a client that still sends them
		// gets a refusal, not a silent no-op.
		{`{"target_at":null}`, false},
		{`{"set_target":true}`, false},
		{`{"status":"open"}`, false},
		{`{"name":null}`, false},
		{`{"description":null}`, false},
		{`{"sort_order":null}`, false},
		{`{"project":null}`, false},
	} {
		var p MilestonePatch
		err := json.Unmarshal([]byte(tc.data), &p)
		if (err == nil) != tc.valid {
			t.Errorf("%s: err=%v", tc.data, err)
		}
	}
}
