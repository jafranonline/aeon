package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxSessionTurns recycles the warm streaming session after this many turns to
// bound the CLI session's accumulated context (each turn re-sends full history).
const maxSessionTurns = 15

// cliSystemPrompt replaces Claude Code's large default agentic system prompt
// (~6k tokens) with a minimal one. Aeon supplies its own instructions and tool
// convention inside each message, so the default prompt is pure overhead —
// replacing it cuts a trivial "hi" from ~6.4k tokens to ~500.
const cliSystemPrompt = "You are a reasoning engine embedded in an agent framework. " +
	"Follow the instructions and output format in each message exactly. " +
	"When asked to invoke a tool, reply with only the specified JSON object."

// cliSession is a long-lived `claude` process in stream-json mode. Keeping it
// warm lets Claude Code's large system prompt stay cached across turns, roughly
// halving per-call latency versus cold-spawning a process each time.
type cliSession struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	stderr *bytes.Buffer
	turns  int
}

func (s *cliSession) close() {
	if s == nil {
		return
	}
	if s.stdin != nil {
		s.stdin.Close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		s.cmd.Process.Kill()
		s.cmd.Wait()
	}
}

type ClaudeCLIProvider struct {
	binary  string
	flags   []string
	timeout time.Duration
	workDir string
	mu      sync.Mutex

	session     *cliSession
	sentCount   int  // messages already delivered to the current warm session
	noStream    bool // set after repeated streaming failures → use one-shot only
	streamFails int
}

func NewClaudeCLI(binary string, flags []string, timeout time.Duration) *ClaudeCLIProvider {
	if binary == "" {
		binary = "claude"
	}
	if timeout == 0 {
		timeout = 120 * time.Second
	}
	// Run claude from a dedicated empty directory. The CLI scans its working dir
	// for a git repo and CLAUDE.md project context on every invocation; pointing
	// it at an empty dir roughly halves per-call latency (~7s → ~3.5s measured),
	// and it needs no project context since it's only used as a reasoning model.
	workDir := filepath.Join(os.TempDir(), "aeon-claude-cwd")
	_ = os.MkdirAll(workDir, 0o755)
	return &ClaudeCLIProvider{
		binary:  binary,
		flags:   flags,
		timeout: timeout,
		workDir: workDir,
	}
}

func (p *ClaudeCLIProvider) Name() string { return "claude_cli" }

// hasModelFlag reports whether the configured flags already set a model,
// so the built-in haiku default doesn't override an explicit choice.
func hasModelFlag(flags []string) bool {
	return hasFlag(flags, "--model") || hasFlag(flags, "-m")
}

// hasFlag reports whether name appears in flags, as "name" or "name=value".
func hasFlag(flags []string, name string) bool {
	for _, f := range flags {
		if f == name || strings.HasPrefix(f, name+"=") {
			return true
		}
	}
	return false
}

func (p *ClaudeCLIProvider) Available() bool {
	_, err := exec.LookPath(p.binary)
	return err == nil
}

func (p *ClaudeCLIProvider) Complete(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()

	// Prefer the warm streaming session (much lower latency). Fall back to a
	// one-shot process if streaming errors for a non-timeout reason, and disable
	// streaming entirely after repeated failures (e.g., a CLI without stream-json).
	if !p.noStream {
		resp, err := p.completeStreaming(ctx, req)
		if err == nil {
			p.streamFails = 0
			return resp, nil
		}
		p.closeSession()
		if ctx.Err() != nil {
			return CompletionResponse{}, err // timeout / cancellation — don't retry
		}
		p.streamFails++
		if p.streamFails >= 2 {
			p.noStream = true
		}
	}

	return p.completeOneShot(ctx, p.buildPrompt(req))
}

// baseArgs builds the common CLI flags. In streaming mode it enables the
// bidirectional stream-json protocol; otherwise it requests a one-shot JSON result.
func (p *ClaudeCLIProvider) baseArgs(streaming bool) []string {
	args := []string{"-p", "--strict-mcp-config"}
	if streaming {
		args = append(args, "--input-format", "stream-json", "--output-format", "stream-json", "--verbose")
	} else {
		args = append(args, "--output-format", "json")
	}
	// Default to haiku: fastest model that reliably follows the tool-call
	// convention. Overridable via a --model flag in config.
	if !hasModelFlag(p.flags) {
		args = append(args, "--model", "haiku")
	}
	// Replace Claude Code's heavy default system prompt unless the user set one.
	if !hasFlag(p.flags, "--system-prompt") {
		args = append(args, "--system-prompt", cliSystemPrompt)
	}
	return append(args, p.flags...)
}

// completeOneShot runs a fresh `claude -p` process per call (the fallback path).
func (p *ClaudeCLIProvider) completeOneShot(ctx context.Context, prompt string) (CompletionResponse, error) {
	cmd := exec.CommandContext(ctx, p.binary, p.baseArgs(false)...)
	if p.workDir != "" {
		cmd.Dir = p.workDir
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Stdin = strings.NewReader(prompt)

	if err := cmd.Run(); err != nil {
		if stderrStr := stderr.String(); stderrStr != "" {
			return CompletionResponse{}, fmt.Errorf("claude cli error: %s", stderrStr)
		}
		return CompletionResponse{}, fmt.Errorf("claude cli error: %w", err)
	}

	return p.parseOutput(stdout.Bytes())
}

// completeStreaming sends one turn to the warm session and reads until the result.
// On a fresh session it sends the full context (system prompt + tools + history);
// on a continuing session it sends only the messages appended since the last turn,
// skipping assistant messages since the session already holds Claude's own replies.
func (p *ClaudeCLIProvider) completeStreaming(ctx context.Context, req CompletionRequest) (CompletionResponse, error) {
	sess, fresh, err := p.ensureSession()
	if err != nil {
		return CompletionResponse{}, err
	}
	if fresh {
		p.sentCount = 0
	}

	var payload string
	switch {
	case p.sentCount == 0:
		// New/recycled session: establish full context.
		payload = p.buildPrompt(req)
	case p.sentCount > len(req.Messages):
		// History shrank (truncation or reset) → session is stale; recycle full.
		p.closeSession()
		if sess, _, err = p.ensureSession(); err != nil {
			return CompletionResponse{}, err
		}
		p.sentCount = 0
		payload = p.buildPrompt(req)
	default:
		payload = buildDelta(req.Messages[p.sentCount:])
		if strings.TrimSpace(payload) == "" {
			payload = "[Continue]"
		}
	}

	msg, _ := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": payload},
	})
	if _, err := sess.stdin.Write(append(msg, '\n')); err != nil {
		return CompletionResponse{}, fmt.Errorf("stream write: %w", err)
	}

	type readResult struct {
		text  string
		usage TokenUsage
		err   error
	}
	done := make(chan readResult, 1)
	go func() {
		for {
			line, err := sess.out.ReadString('\n')
			if err != nil {
				stderr := strings.TrimSpace(sess.stderr.String())
				done <- readResult{err: fmt.Errorf("stream read: %w (stderr: %s)", err, stderr)}
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var ev struct {
				Type         string       `json:"type"`
				Subtype      string       `json:"subtype"`
				Result       string       `json:"result"`
				IsError      bool         `json:"is_error"`
				TotalCostUSD float64      `json:"total_cost_usd"`
				Usage        cliUsageJSON `json:"usage"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			if ev.Type == "result" {
				if ev.IsError {
					done <- readResult{err: fmt.Errorf("claude result error: %s", ev.Subtype)}
					return
				}
				done <- readResult{text: ev.Result, usage: toTokenUsage(ev.Usage, ev.TotalCostUSD)}
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
		return CompletionResponse{}, ctx.Err()
	case r := <-done:
		if r.err != nil {
			return CompletionResponse{}, r.err
		}
		sess.turns++
		p.sentCount = len(req.Messages)
		return p.buildResponse(r.text, r.usage), nil
	}
}

// buildDelta formats the messages appended since the last streamed turn, sending
// only user and tool-result messages — the warm session already contains Claude's
// own assistant replies, so re-sending them would duplicate context.
func buildDelta(messages []Message) string {
	var b strings.Builder
	for _, m := range messages {
		switch m.Role {
		case "user":
			b.WriteString("[User]\n")
			b.WriteString(m.Content)
			b.WriteString("\n\n")
		case "tool":
			b.WriteString("[Tool Result]\n")
			b.WriteString(m.Content)
			b.WriteString("\n\n")
		}
	}
	return b.String()
}

// ensureSession returns a live streaming session, starting or recycling one as
// needed. The bool is true when a new process was started (context must be resent).
func (p *ClaudeCLIProvider) ensureSession() (*cliSession, bool, error) {
	if p.session != nil && p.session.turns < maxSessionTurns {
		return p.session, false, nil
	}
	p.closeSession()

	cmd := exec.Command(p.binary, p.baseArgs(true)...)
	if p.workDir != "" {
		cmd.Dir = p.workDir
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, false, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}

	p.session = &cliSession{
		cmd:    cmd,
		stdin:  stdin,
		out:    bufio.NewReaderSize(stdout, 1<<20),
		stderr: &stderr,
	}
	return p.session, true, nil
}

func (p *ClaudeCLIProvider) closeSession() {
	if p.session != nil {
		p.session.close()
		p.session = nil
	}
}

// Close terminates any warm session. Safe to call on shutdown.
func (p *ClaudeCLIProvider) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closeSession()
}

func (p *ClaudeCLIProvider) buildPrompt(req CompletionRequest) string {
	var b strings.Builder

	if req.SystemPrompt != "" {
		b.WriteString("[System]\n")
		b.WriteString(req.SystemPrompt)
		b.WriteString("\n\n")
	}

	if len(req.Tools) > 0 {
		b.WriteString("[Available Tools]\n")
		for _, t := range req.Tools {
			paramsJSON, _ := json.Marshal(t.Parameters)
			b.WriteString(fmt.Sprintf("- %s: %s\n  Parameters: %s\n", t.Name, t.Description, string(paramsJSON)))
		}
		b.WriteString("\nTo use a tool, respond with JSON: {\"tool\": \"name\", \"arguments\": {...}}\n\n")
	}

	for _, m := range req.Messages {
		switch m.Role {
		case "user":
			b.WriteString("[User]\n")
			b.WriteString(m.Content)
			b.WriteString("\n\n")
		case "assistant":
			b.WriteString("[Assistant]\n")
			b.WriteString(m.Content)
			b.WriteString("\n\n")
		case "tool":
			b.WriteString("[Tool Result]\n")
			b.WriteString(m.Content)
			b.WriteString("\n\n")
		}
	}

	return b.String()
}

// claudeCLIResponse represents the JSON output from `claude -p --output-format json`
type claudeCLIResponse struct {
	Type    string `json:"type"`
	Content string `json:"content"`
	Result  string `json:"result"`
	// Sometimes the output is an array of content blocks
	ContentBlocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content_blocks"`
	TotalCostUSD float64      `json:"total_cost_usd"`
	Usage        cliUsageJSON `json:"usage"`
}

// cliUsageJSON mirrors the usage block the CLI reports for a turn.
type cliUsageJSON struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// toTokenUsage folds the CLI's usage/cost fields into the provider-neutral type.
// Input includes cached tokens so the count reflects total context processed.
func toTokenUsage(u cliUsageJSON, costUSD float64) TokenUsage {
	return TokenUsage{
		InputTokens:  u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens,
		OutputTokens: u.OutputTokens,
		CostUSD:      costUSD,
	}
}

func (p *ClaudeCLIProvider) parseOutput(data []byte) (CompletionResponse, error) {
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return CompletionResponse{}, fmt.Errorf("empty response from claude cli")
	}

	// Try parsing the CLI's JSON envelope; fall back to raw text.
	content := string(data)
	var resp claudeCLIResponse
	if err := json.Unmarshal(data, &resp); err == nil {
		if resp.Result != "" {
			content = resp.Result
		} else if resp.Content != "" {
			content = resp.Content
		} else if len(resp.ContentBlocks) > 0 {
			var parts []string
			for _, block := range resp.ContentBlocks {
				if block.Type == "text" {
					parts = append(parts, block.Text)
				}
			}
			content = strings.Join(parts, "")
		}
	}

	return p.buildResponse(content, toTokenUsage(resp.Usage, resp.TotalCostUSD)), nil
}

// buildResponse turns model text into a CompletionResponse, extracting a tool
// call if the text follows the {"tool":...,"arguments":...} convention. Without
// this the model's tool directives are chat-only and no tool ever fires.
func (p *ClaudeCLIProvider) buildResponse(content string, usage TokenUsage) CompletionResponse {
	if text, call, ok := extractToolCall(content); ok {
		return CompletionResponse{
			Content:   text,
			ToolCalls: []ToolCall{call},
			Usage:     usage,
			Provider:  p.Name(),
		}
	}
	return CompletionResponse{
		Content:  content,
		Usage:    usage,
		Provider: p.Name(),
	}
}

// extractToolCall scans model text for a {"tool":"name","arguments":{...}} object
// (optionally wrapped in a ```json fence or preceded by prose) and, if found,
// returns any surrounding text plus the parsed tool call. The arguments object is
// re-marshaled to a JSON string, matching what the registry and other providers expect.
func extractToolCall(content string) (text string, call ToolCall, ok bool) {
	trimmed := stripCodeFence(strings.TrimSpace(content))

	start := strings.Index(trimmed, "{")
	if start < 0 {
		return "", ToolCall{}, false
	}

	// Decode the first JSON object starting at the opening brace; tolerate any
	// trailing content after it via the streaming decoder.
	dec := json.NewDecoder(strings.NewReader(trimmed[start:]))
	var raw struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := dec.Decode(&raw); err != nil || raw.Tool == "" {
		return "", ToolCall{}, false
	}

	args := "{}"
	if len(raw.Arguments) > 0 {
		args = string(raw.Arguments)
	}

	return strings.TrimSpace(trimmed[:start]), ToolCall{
		ID:        fmt.Sprintf("cli_%d", time.Now().UnixNano()),
		Name:      raw.Tool,
		Arguments: args,
	}, true
}

// stripCodeFence removes a surrounding ```...``` markdown fence if present.
func stripCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	// Drop the opening fence line (``` or ```json) and the trailing fence.
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		s = s[nl+1:]
	}
	if end := strings.LastIndex(s, "```"); end >= 0 {
		s = s[:end]
	}
	return strings.TrimSpace(s)
}
