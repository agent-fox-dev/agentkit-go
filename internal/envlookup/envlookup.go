// Package envlookup is the order every provider, and the root package on its
// behalf, reads its environment variables in.
package envlookup

import "os"

// Env resolves a variable: a non-empty value in Set wins, then one in
// Override, then Getenv (os.Getenv when nil). An empty value is unset at
// every step.
type Env struct {
	Set      map[string]string
	Override map[string]string
	Getenv   func(string) string
}

// Get returns the value of name, or "" when it is unset or empty.
func (e Env) Get(name string) string {
	if v := e.Set[name]; v != "" {
		return v
	}
	if v := e.Override[name]; v != "" {
		return v
	}
	if e.Getenv != nil {
		return e.Getenv(name)
	}
	return os.Getenv(name)
}

// Lookup returns the value of name and whether it is set and non-empty.
func (e Env) Lookup(name string) (string, bool) {
	v := e.Get(name)
	return v, v != ""
}
