package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func testResolver(vars map[string]string, cmdOut string, cmdErr error) valueResolver {
	return valueResolver{
		lookupEnv: func(name string) (string, bool) {
			v, ok := vars[name]
			return v, ok
		},
		run: func(_ context.Context, command string) (string, error) {
			if cmdErr != nil {
				return "", cmdErr
			}
			return cmdOut, nil
		},
	}
}

func TestResolveValueSubstitutesVariables(t *testing.T) {
	r := testResolver(map[string]string{"TOKEN": "abc", "DIR": "/tmp"}, "", nil)
	cases := []struct{ raw, want string }{
		{"${TOKEN}", "abc"},
		{"$TOKEN/x", "abc/x"},
		{"Bearer ${TOKEN}", "Bearer abc"},
		{"${DIR}/a/$TOKEN", "/tmp/a/abc"},
		{"plain", "plain"},
		{"a $ b", "a $ b"},
	}
	for _, c := range cases {
		got, err := r.resolve(context.Background(), "header \"X\"", c.raw)
		if err != nil {
			t.Errorf("resolve(%q): %v", c.raw, err)
			continue
		}
		if got != c.want {
			t.Errorf("resolve(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestResolveValueKeepsEscapes(t *testing.T) {
	r := testResolver(nil, "", nil)
	cases := []struct{ raw, want string }{
		{"$$literal", "$literal"},
		{"$!literal", "!literal"},
		{"cost: $$5", "cost: $5"},
	}
	for _, c := range cases {
		got, err := r.resolve(context.Background(), "env \"E\"", c.raw)
		if err != nil {
			t.Errorf("resolve(%q): %v", c.raw, err)
			continue
		}
		if got != c.want {
			t.Errorf("resolve(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
}

func TestResolveValueReportsAMissingVariable(t *testing.T) {
	r := testResolver(map[string]string{}, "", nil)
	_, err := r.resolve(context.Background(), `header "Authorization"`, "Bearer ${NOPE}")
	if err == nil {
		t.Fatal("resolve returned no error for a missing variable")
	}
	want := `Failed to resolve header "Authorization" from environment variable: NOPE`
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error = %q, want it to contain %q", err.Error(), want)
	}
}

func TestResolveValueRunsALeadingCommand(t *testing.T) {
	r := testResolver(nil, "secret\n", nil)
	got, err := r.resolve(context.Background(), `oauth.clientSecret`, "!pass show mcp")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got != "secret" {
		t.Errorf("resolve = %q, want secret", got)
	}
}

func TestResolveValueReportsACommandFailure(t *testing.T) {
	r := testResolver(nil, "", errors.New("exit status 1"))
	_, err := r.resolve(context.Background(), `env "TOKEN"`, "!false")
	if err == nil {
		t.Fatal("resolve returned no error for a failing command")
	}
	if !strings.Contains(err.Error(), `Failed to resolve env "TOKEN" from command`) {
		t.Errorf("error = %q, want it to name the value and the command", err.Error())
	}
}
