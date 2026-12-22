package mcp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// resolveCommandTimeout bounds how long a !command value may run, so a
// misbehaving command cannot block a server's connect past its budget.
const resolveCommandTimeout = 10 * time.Second

// valueResolver resolves the variable and command references in a
// configuration value.
type valueResolver struct {
	lookupEnv func(string) (string, bool)
	run       func(ctx context.Context, command string) (string, error)
}

// resolverFor builds a resolver whose variables and command environment come
// from env, or from the process environment when env is empty.
func resolverFor(env []string) valueResolver {
	if len(env) == 0 {
		env = os.Environ()
	}
	vars := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	return valueResolver{
		lookupEnv: func(name string) (string, bool) {
			v, ok := vars[name]
			return v, ok
		},
		run: func(ctx context.Context, command string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, resolveCommandTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", "-c", command)
			cmd.Env = env
			out, err := cmd.Output()
			if err != nil {
				return "", err
			}
			return strings.TrimRight(string(out), "\r\n"), nil
		},
	}
}

// resolve substitutes $VAR, ${VAR} and the $$ / $! escapes in raw, or runs
// raw's leading !command and takes its output. desc names the value in error
// messages ("env \"TOKEN\"", "header \"Authorization\"", "oauth.clientSecret");
// a resolved value never appears in an error.
func (r valueResolver) resolve(ctx context.Context, desc, raw string) (string, error) {
	if strings.HasPrefix(raw, "!") {
		out, err := r.run(ctx, raw[1:])
		if err != nil {
			return "", fmt.Errorf("Failed to resolve %s from command: %w", desc, err)
		}
		return strings.TrimRight(out, "\r\n"), nil
	}
	var b strings.Builder
	for i := 0; i < len(raw); {
		c := raw[i]
		if c != '$' || i+1 >= len(raw) {
			b.WriteByte(c)
			i++
			continue
		}
		switch next := raw[i+1]; {
		case next == '$':
			b.WriteByte('$')
			i += 2
		case next == '!':
			b.WriteByte('!')
			i += 2
		case next == '{':
			end := strings.IndexByte(raw[i+2:], '}')
			if end < 0 {
				b.WriteByte('$')
				i++
				continue
			}
			name := raw[i+2 : i+2+end]
			val, ok := r.lookupEnv(name)
			if !ok {
				return "", fmt.Errorf("Failed to resolve %s from environment variable: %s", desc, name)
			}
			b.WriteString(val)
			i = i + 2 + end + 1
		default:
			n := 0
			for n < len(raw)-(i+1) && isVarNameByte(raw[i+1+n], n == 0) {
				n++
			}
			if n == 0 {
				b.WriteByte('$')
				i++
				continue
			}
			name := raw[i+1 : i+1+n]
			val, ok := r.lookupEnv(name)
			if !ok {
				return "", fmt.Errorf("Failed to resolve %s from environment variable: %s", desc, name)
			}
			b.WriteString(val)
			i += 1 + n
		}
	}
	return b.String(), nil
}

// isVarNameByte reports whether c may appear in a variable name: a letter or
// underscore to start with, then letters, digits or underscores.
func isVarNameByte(c byte, first bool) bool {
	if c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
		return true
	}
	return !first && c >= '0' && c <= '9'
}

// resolveEnvValues resolves every value of a server's env map, in sorted key
// order so diagnostics do not depend on map iteration.
func resolveEnvValues(ctx context.Context, env map[string]string, opts Options) (map[string]string, error) {
	if len(env) == 0 {
		return env, nil
	}
	r := resolverFor(opts.Env)
	out := make(map[string]string, len(env))
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		resolved, err := r.resolve(ctx, fmt.Sprintf("env %q", k), env[k])
		if err != nil {
			return nil, err
		}
		out[k] = resolved
	}
	return out, nil
}
