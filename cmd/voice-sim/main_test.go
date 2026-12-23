package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestJSONL(t *testing.T) {
	const script = `{"op":"presence","manager":"m1","device":"browser"}
{"op":"presence","manager":"m2","device":"mobile","routed":true}
{"op":"offer","call":"c1","mode":"queue","responsible":"m2"}
{"op":"tick","seconds":8}
{"op":"accept","manager":"m2","call":"c1","revision":1,"request":"r1"}
{"op":"decline","manager":"m1","call":"c1","revision":2}
{"op":"cancel","call":"c1"}
{"op":"offer","call":"c2","mode":"first"}
{"op":"accept","manager":"m2","call":"c2","revision":4,"request":"r2"}
{"op":"accept","manager":"m1","call":"c2","revision":3,"request":"r3"}
{"op":"connected","manager":"m2","call":"c2","revision":4}
{"op":"end","manager":"m2","call":"c2","revision":4}
{"op":"offer","call":"private-data","mode":"first"}
{"op":"dial","number":"private-data"}
`
	var buf bytes.Buffer
	if err := run(strings.NewReader(script), &buf); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "private-data") {
		t.Fatal("unsafe echo")
	}
	dec := json.NewDecoder(&buf)
	v := make([]response, 14)
	for i := range v {
		if err := dec.Decode(&v[i]); err != nil {
			t.Fatal(err)
		}
	}
	if v[2].Events[0].Manager != "m2" || v[3].Events[0].Kind != "withdrawn" || v[3].Events[1].Manager != "m1" || v[4].Error == "" || len(v[7].Events) != 2 || v[8].Events[1].Kind != "assigned" || v[9].Error == "" || v[10].State.Managers["m2"] != "busy" || len(v[11].State.Calls) != 0 || v[12].Error == "" || v[13].Error == "" {
		t.Fatalf("bad event sequence: %v", v)
	}
}
