package envlookup

import "testing"

func TestLookup_ReadsSetThenOverrideThenGetenvThenTheProcess(t *testing.T) {
	t.Setenv("AGENTKIT_TEST_VAR", "proc")
	getenv := func(string) string { return "get" }
	noEnv := func(string) string { return "" }
	for _, c := range []struct {
		name   string
		e      Env
		want   string
		wantOK bool
	}{
		{"a non-empty Set value wins", Env{Set: map[string]string{"AGENTKIT_TEST_VAR": "env"},
			Override: map[string]string{"AGENTKIT_TEST_VAR": "over"}, Getenv: getenv}, "env", true},
		{"an empty Set value falls through to Override", Env{Set: map[string]string{"AGENTKIT_TEST_VAR": ""},
			Override: map[string]string{"AGENTKIT_TEST_VAR": "over"}, Getenv: getenv}, "over", true},
		{"an empty Set value falls through to Getenv", Env{Set: map[string]string{"AGENTKIT_TEST_VAR": ""}, Getenv: getenv}, "get", true},
		{"a Getenv hides the process", Env{Getenv: noEnv}, "", false},
		{"no Getenv reads the process", Env{}, "proc", true},
	} {
		if v, ok := c.e.Lookup("AGENTKIT_TEST_VAR"); v != c.want || ok != c.wantOK {
			t.Errorf("%s: Lookup = %q, %v; want %q, %v", c.name, v, ok, c.want, c.wantOK)
		}
		if v := c.e.Get("AGENTKIT_TEST_VAR"); v != c.want {
			t.Errorf("%s: Get = %q; want %q", c.name, v, c.want)
		}
	}
}

func TestLookup_AnEmptyProcessValueIsUnset(t *testing.T) {
	t.Setenv("AGENTKIT_TEST_VAR", "")
	if v, ok := (Env{}).Lookup("AGENTKIT_TEST_VAR"); v != "" || ok {
		t.Errorf("Lookup = %q, %v; want unset", v, ok)
	}
}
