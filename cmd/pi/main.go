// Command pi is the Go port of the pi coding agent CLI.
//
// Usage:
//
//	pi [flags] "your prompt"          run a single prompt (print mode)
//	pi [flags]                        interactive REPL
//	pi models                         list available models
//
// Flags:
//
//	-m, --model   model spec ("provider/id" or bare id); default anthropic/claude-opus-5-5
//	-p, --print   print mode (non-interactive); also implied when a prompt arg is given
//	    --system  override the system prompt
//	-C, --cwd     working directory (default: current directory)
//	    --think   reasoning level: off|minimal|low|medium|high|xhigh
//	    --no-mcp  do not start the MCP servers the configuration names
//	    --trust-project  trust the current project (read its mcp.json)
package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/witsaba/go-pi/agent"
	"github.com/witsaba/go-pi/ai"
	"github.com/witsaba/go-pi/coding"
	"github.com/witsaba/go-pi/mcp"
)

// requireProviderAuth refuses a provider whose auth is not configured, as pi's
// coding agent gates on the provider's auth check rather than on an API key.
// The CLI hands its session no key: like pi's model runtime, the request
// resolves the provider's auth itself — compat's Stream injects an env API
// key, an Anthropic auth token or workload identity federation (upstream
// a9424cd43) authenticates in the adapter, and a Cloudflare model goes
// through the built-in Models, whose auth fills its endpoint's account and
// gateway ids from the environment.
func requireProviderAuth(provider string) error {
	check, err := ai.BuiltinModels(nil).CheckAuth(context.Background(), provider)
	if err != nil {
		return err
	}
	if check != nil {
		return nil
	}
	switch provider {
	case "cloudflare-workers-ai":
		return fmt.Errorf("no credentials found for provider %q (set CLOUDFLARE_API_KEY and CLOUDFLARE_ACCOUNT_ID)", provider)
	case "cloudflare-ai-gateway":
		return fmt.Errorf("no credentials found for provider %q (set CLOUDFLARE_API_KEY, CLOUDFLARE_ACCOUNT_ID and CLOUDFLARE_GATEWAY_ID)", provider)
	}
	return fmt.Errorf("no credentials found for provider %q (set the appropriate *_API_KEY env var)", provider)
}

// newSession builds the CLI's session. It holds no key, and has no model
// runtime of its own: each request resolves its auth through compat (see
// requireProviderAuth).
func newSession(model *ai.Model, cwd, system, think string, extraTools []agent.AgentTool) (*coding.Session, error) {
	return coding.NewSession(coding.SessionOptions{
		Model:         model,
		Cwd:           cwd,
		SystemPrompt:  system,
		ThinkingLevel: agent.ThinkingLevel(think),
		// pi enables compaction by default (settings compaction.enabled ?? true).
		Compaction: coding.DefaultCompactionSettings(),
		// The MCP servers' tools are custom tools: they join the built-in
		// set and are declared to the model like any other.
		CustomTools: extraTools,
	})
}

// mcpStartup is what the MCP bridge contributed to the session.
type mcpStartup struct {
	// bridge holds the connected servers; it is nil when MCP is disabled or
	// when no server was configured.
	bridge *mcp.Bridge
	// tools are the tools the connected servers expose.
	tools []agent.AgentTool
	// servers are the names of the connected servers.
	servers []string
	// notes report what could not be used.
	notes []string
}

// startMCP reads the MCP configuration for the session and connects to the
// servers it names. A configuration that cannot be read, or a server that
// cannot be started, is reported as a note: the session still starts, with
// the tools of the servers that did connect.
func startMCP(ctx context.Context, cwd string, trustProject, disabled bool) mcpStartup {
	if disabled {
		return mcpStartup{}
	}
	cfg, err := mcp.DefaultLoader(cwd, trustProject).Load()
	if err != nil {
		return mcpStartup{notes: []string{err.Error()}}
	}
	var startup mcpStartup
	for _, d := range cfg.Diagnostics {
		startup.notes = append(startup.notes, d.String())
	}
	if len(cfg.Servers) == 0 {
		return startup
	}
	bridge := mcp.Connect(ctx, cfg, mcp.Options{WorkDir: cwd})
	startup.bridge = bridge
	for _, srv := range bridge.Servers {
		startup.servers = append(startup.servers, srv.Name)
	}
	startup.tools = bridge.Tools()
	// Tools() records a diagnostic for every tool it could not build, so the
	// bridge's diagnostics are copied after the call, not before it.
	for _, d := range bridge.Diagnostics {
		startup.notes = append(startup.notes, d.String())
	}
	return startup
}

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "models" {
		listModels(args[1:])
		return
	}
	if len(args) > 0 && args[0] == "sessions" {
		listSessions()
		return
	}

	opts := parseArgs(args)
	if opts.help {
		usage()
		return
	}
	modelSpec, system, cwd, think, resumePath := opts.modelSpec, opts.system, opts.cwd, opts.think, opts.resumePath
	printMode, continueLatest := opts.printMode, opts.continueLatest
	promptParts := opts.promptParts

	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	// The signal-aware context starts before the session: the MCP servers it
	// starts live as long as the session does.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// Load the resumed session (if any) before resolving the model so the
	// session's saved model/thinking level can be restored (pi createAgentSession
	// restores both from the session context).
	if resumePath == "" && continueLatest {
		if latest, ok := coding.LatestSession(cwd, ""); ok {
			resumePath = latest.Path
		}
	}
	var resumeBranch *coding.BranchProjection
	var resumeHasThinkingEntry bool
	if resumePath != "" {
		tree, err := coding.LoadSessionTree(resumePath)
		if err != nil {
			fatal(err)
		}
		branch := tree.BuildProjection()
		resumeBranch = &branch
		for _, e := range tree.Entries {
			if e.Type == "thinking_level_change" {
				resumeHasThinkingEntry = true
				break
			}
		}
	}

	var model *ai.Model
	parsedThink := ""
	if modelSpec == "" && resumeBranch != nil && resumeBranch.Provider != "" && resumeBranch.ModelID != "" {
		// Restore the session's model when no -m flag is given.
		model = ai.GetModel(resumeBranch.Provider, resumeBranch.ModelID)
		if model == nil {
			fmt.Fprintf(os.Stderr, "\033[33mWarning: Could not restore model %s/%s\033[0m\n", resumeBranch.Provider, resumeBranch.ModelID)
		}
	}
	if model == nil {
		resolved, err := coding.ResolveModelPattern(modelSpec)
		if err != nil {
			fatal(err)
		}
		if resolved.Warning != "" {
			fmt.Fprintf(os.Stderr, "\033[33mWarning: %s\033[0m\n", resolved.Warning)
		}
		model = resolved.Model
		parsedThink = resolved.ThinkingLevel
	}
	if err := requireProviderAuth(model.Provider); err != nil {
		fatal(err)
	}

	// Thinking level priority: --think flag, then a ":level" suffix on -m, then
	// the resumed session's recorded level (when one was recorded).
	if think == "" {
		think = parsedThink
	}
	if think == "" && resumeBranch != nil && resumeHasThinkingEntry {
		think = resumeBranch.ThinkingLevel
	}

	startup := startMCP(ctx, cwd, opts.trustProject, opts.noMCP)
	for _, note := range startup.notes {
		fmt.Fprintf(os.Stderr, "\033[33mWarning: %s\033[0m\n", note)
	}
	if startup.bridge != nil {
		defer startup.bridge.Close()
		onExit(func() { _ = startup.bridge.Close() })
	}

	sess, err := newSession(model, cwd, system, think, startup.tools)
	if err != nil {
		fatal(err)
	}

	if resumePath != "" {
		if rec := resume(sess, resumePath, *resumeBranch, resumeHasThinkingEntry); rec != nil {
			defer rec.Close()
		}
		fmt.Fprintf(os.Stderr, "\033[2mresumed %d messages from %s\033[0m\n", len(resumeBranch.Messages), resumePath)
	} else {
		// Record this session to disk (model_change + thinking_level_change,
		// like pi's createAgentSession for new sessions).
		if rec, err := coding.StartSession(cwd, model, string(sess.Agent.State().ThinkingLevel)); err == nil {
			sess.Record(rec)
			defer rec.Close()
		}
	}

	prompt := strings.Join(promptParts, " ")
	if prompt != "" || printMode {
		if prompt == "" {
			fatal(fmt.Errorf("print mode requires a prompt"))
		}
		out, err := sess.RunPrint(ctx, os.Stdout, prompt)
		fmt.Println()
		if err != nil {
			fatal(err)
		}
		_ = out
		return
	}

	interactive(ctx, sess, model, startup)
}

// cliOptions are the command line options the CLI understands.
type cliOptions struct {
	modelSpec      string
	system         string
	cwd            string
	think          string
	resumePath     string
	printMode      bool
	continueLatest bool
	// noMCP disables the MCP servers the configuration asks for.
	noMCP bool
	// trustProject allows the project's own mcp.json to be read.
	trustProject bool
	help         bool
	promptParts  []string
}

// parseArgs reads the CLI's flags. An unknown flag is part of the prompt,
// like pi's.
func parseArgs(args []string) cliOptions {
	var opts cliOptions
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "-m" || a == "--model":
			opts.modelSpec = next()
		case strings.HasPrefix(a, "--model="):
			opts.modelSpec = strings.TrimPrefix(a, "--model=")
		case a == "-p" || a == "--print":
			opts.printMode = true
		case a == "--system":
			opts.system = next()
		case a == "-C" || a == "--cwd":
			opts.cwd = next()
		case a == "--think":
			opts.think = next()
		case a == "-c" || a == "--continue":
			opts.continueLatest = true
		case a == "--resume":
			opts.resumePath = next()
		case a == "--no-mcp":
			opts.noMCP = true
		case a == "--trust-project":
			opts.trustProject = true
		case a == "-h" || a == "--help":
			opts.help = true
			return opts
		default:
			opts.promptParts = append(opts.promptParts, a)
		}
	}
	return opts
}

// resume continues sess from the session file at path, whose active branch is
// branch: its messages and newest compaction (Session.LoadBranch, so the next
// compaction extends that one). Recording then APPENDS to the same file (pi
// setSessionFile), never forking a new one; the recorder it returns, when
// the file opened, must be closed.
func resume(sess *coding.Session, path string, branch coding.BranchProjection, hasThinkingEntry bool) *coding.SessionRecorder {
	sess.LoadBranch(branch)
	rec, err := coding.ResumeSession(path)
	if err != nil {
		return nil
	}
	if !hasThinkingEntry {
		// pi appends a thinking_level_change when the resumed session lacks
		// one (sdk.ts:359-361).
		rec.RecordThinkingLevel(string(sess.Agent.State().ThinkingLevel))
	}
	sess.Record(rec)
	return rec
}

func interactive(ctx context.Context, sess *coding.Session, model *ai.Model, startup mcpStartup) {
	banner := fmt.Sprintf("\033[1mpi\033[0m (go) · %s/%s · cwd %s", model.Provider, model.ID, sess.Cwd)
	if len(startup.servers) > 0 {
		banner += " · mcp: " + strings.Join(startup.servers, ", ")
	}
	fmt.Println(banner)
	fmt.Println("Type your message. /help for commands, Ctrl-D or /quit to exit.")
	reader := bufio.NewReader(os.Stdin)
	for {
		fmt.Print("\n\033[1m> \033[0m")
		line, err := reader.ReadString('\n')
		if err != nil {
			fmt.Println()
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "/") {
			if quit := handleSlash(sess, line); quit {
				return
			}
			continue
		}
		if _, err := sess.RunPrint(ctx, os.Stdout, line); err != nil {
			fmt.Fprintf(os.Stderr, "\n\033[31merror: %v\033[0m\n", err)
		}
		fmt.Println()
	}
}

var slashHelp = []struct{ name, desc string }{
	{"/help", "show this help"},
	{"/model <spec>", "switch model (keeps transcript)"},
	{"/models [filter]", "list available models"},
	{"/think <level>", "set reasoning: off|minimal|low|medium|high|xhigh"},
	{"/new", "clear the transcript and start fresh"},
	{"/session", "show current session info"},
	{"/sessions", "list saved sessions for this directory"},
	{"/copy", "print the last assistant message"},
	{"/quit", "exit (alias /exit)"},
}

// handleSlash dispatches a slash command, returning true to quit.
func handleSlash(sess *coding.Session, line string) bool {
	parts := strings.Fields(line)
	cmd := parts[0]
	arg := strings.TrimSpace(strings.TrimPrefix(line, cmd))
	switch cmd {
	case "/quit", "/exit":
		return true
	case "/help":
		for _, c := range slashHelp {
			fmt.Printf("  \033[1m%-18s\033[0m %s\n", c.name, c.desc)
		}
	case "/models":
		listModels(parts[1:])
	case "/model":
		if arg == "" {
			fmt.Printf("current: %s/%s\n", sess.Model.Provider, sess.Model.ID)
			break
		}
		m, err := coding.ResolveModel(arg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "\033[31m%v\033[0m\n", err)
			break
		}
		if err := requireProviderAuth(m.Provider); err != nil {
			fmt.Fprintf(os.Stderr, "\033[31m%v\033[0m\n", err)
			break
		}
		sess.SetModel(m)
		fmt.Printf("switched to %s/%s\n", m.Provider, m.ID)
	case "/think":
		sess.SetThinkingLevel(agent.ThinkingLevel(arg))
		fmt.Printf("thinking level: %s\n", arg)
	case "/new":
		if err := sess.Reset(); err != nil {
			fmt.Fprintf(os.Stderr, "\033[31m%v\033[0m\n", err)
			break
		}
		fmt.Println("started a new transcript")
	case "/session":
		if sess.Recorder != nil {
			fmt.Printf("id %s · %d messages · %s\n", sess.Recorder.ID(), len(sess.History()), sess.Recorder.Path())
		} else {
			fmt.Printf("%d messages (not recording)\n", len(sess.History()))
		}
	case "/sessions":
		listSessions()
	case "/copy":
		fmt.Println(sess.LastAssistantText())
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (try /help)\n", cmd)
	}
	return false
}

func listModels(args []string) {
	filter := ""
	if len(args) > 0 {
		filter = args[0]
	}
	for _, provider := range sortedProviders() {
		var ids []string
		for _, m := range ai.GetModels(provider) {
			if filter == "" || strings.Contains(m.ID, filter) || strings.Contains(provider, filter) {
				ids = append(ids, m.ID)
			}
		}
		if len(ids) == 0 {
			continue
		}
		fmt.Printf("\033[1m%s\033[0m\n", provider)
		sortStrings(ids)
		for _, id := range ids {
			fmt.Printf("  %s\n", id)
		}
	}
}

func listSessions() {
	cwd, _ := os.Getwd()
	infos := coding.ListSessions(cwd, "")
	if len(infos) == 0 {
		fmt.Println("No sessions for this directory.")
		return
	}
	for _, s := range infos {
		fmt.Printf("%s  %s  %d msgs  %s\n", s.Timestamp, s.ID, s.Messages, s.Path)
	}
}

func usage() {
	fmt.Print(`pi - Go port of the pi coding agent

Usage:
  pi [flags] "your prompt"   run a single prompt (print mode)
  pi [flags]                 interactive REPL
  pi models [filter]         list available models
  pi sessions                list saved sessions for this directory

Flags:
  -m, --model SPEC   model ("provider/id" or bare id); default anthropic/claude-opus-5-5
  -p, --print        print mode (non-interactive)
  -c, --continue     resume the most recent session for this directory
      --resume PATH  resume a specific session file
      --system TEXT  override the system prompt
  -C, --cwd DIR      working directory (default: current)
      --think LEVEL  reasoning: off|minimal|low|medium|high|xhigh
      --no-mcp       do not start the MCP servers the configuration names
      --trust-project  trust this project, so its mcp.json is read
  -h, --help         show this help
`)
}

func fatal(err error) {
	runExitHooks()
	fmt.Fprintf(os.Stderr, "pi: %v\n", err)
	os.Exit(1)
}

// exitHooks are the cleanups that run when the CLI exits through fatal, where
// deferred functions do not run. The MCP servers are registered here so a
// failed request does not leave their processes behind.
var exitHooks []func()

// runExitHooks runs the registered cleanups once, in registration order.
func runExitHooks() {
	hooks := exitHooks
	exitHooks = nil
	for _, hook := range hooks {
		hook()
	}
}

// onExit registers a cleanup that fatal runs before it exits.
func onExit(hook func()) { exitHooks = append(exitHooks, hook) }

func sortedProviders() []string {
	p := ai.GetProviders()
	sortStrings(p)
	return p
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
