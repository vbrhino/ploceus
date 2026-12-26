package main

import "testing"

// Catches: a stand-in in the cluster that signs in anybody, because its word didn't arrive.
func TestNoStandInWithoutItsWord(t *testing.T) {
	env := map[string]string{"CLIENT_ID": "app"}
	get := func(name string) string { return env[name] }
	if _, err := config(get); err == nil {
		t.Error("a stand-in without a word")
	}
	env["WORD"] = "w"
	if c, err := config(get); err != nil || c.Word != "w" {
		t.Error(c.Word, err)
	}
}
