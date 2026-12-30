package lsp

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"sort"
	"strconv"
	"strings"

	"github.com/r9s-ai/open-next-router/onr-core/pkg/dsllang"
	"github.com/r9s-ai/open-next-router/onr-core/pkg/dslspec"
)

var ServerVersion = "dev"

type Server struct {
	in     *bufio.Reader
	out    io.Writer
	logger *log.Logger

	docs         map[string]string
	shuttingDown bool
}

// NewServer returns a non-nil LSP server.
func NewServer(in io.Reader, out io.Writer, logger *log.Logger) *Server {
	return &Server{
		in:     bufio.NewReader(in),
		out:    out,
		logger: logger,
		docs:   map[string]string{},
	}
}

type inboundMessage struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
}

type respError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type publishDiagnosticsParams struct {
	URI         string       `json:"uri"`
	Diagnostics []Diagnostic `json:"diagnostics"`
}

type initializeResult struct {
	Capabilities serverCapabilities `json:"capabilities"`
	ServerInfo   serverInfo         `json:"serverInfo"`
}

type serverInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type serverCapabilities struct {
	TextDocumentSync       int                    `json:"textDocumentSync"`
	CompletionProvider     *completionProvider    `json:"completionProvider,omitempty"`
	HoverProvider          bool                   `json:"hoverProvider"`
	DocumentFormatting     bool                   `json:"documentFormattingProvider"`
	SemanticTokensProvider *semanticTokensOptions `json:"semanticTokensProvider,omitempty"`
}

type semanticTokensOptions struct {
	Legend dsllang.SemanticTokenLegend `json:"legend"`
	Full   bool                        `json:"full"`
}

type semanticTokensParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
}

type completionProvider struct {
	ResolveProvider   bool     `json:"resolveProvider"`
	TriggerCharacters []string `json:"triggerCharacters,omitempty"`
}

type textDocumentIdentifier struct {
	URI string `json:"uri"`
}

type textDocumentItem struct {
	URI  string `json:"uri"`
	Text string `json:"text"`
}

type didOpenParams struct {
	TextDocument textDocumentItem `json:"textDocument"`
}

type versionedTextDocumentIdentifier struct {
	URI string `json:"uri"`
}

type textDocumentContentChangeEvent struct {
	Text string `json:"text"`
}

type didChangeParams struct {
	TextDocument   versionedTextDocumentIdentifier  `json:"textDocument"`
	ContentChanges []textDocumentContentChangeEvent `json:"contentChanges"`
}

type completionParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
}

type hoverParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
}

type formattingOptions = dsllang.FormatOptions

type formattingParams struct {
	TextDocument textDocumentIdentifier `json:"textDocument"`
	Options      formattingOptions      `json:"options"`
}

type Position = dsllang.Position

type Range = dsllang.Range

type Diagnostic = dsllang.Diagnostic

type MarkupContent struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type Hover struct {
	Contents MarkupContent `json:"contents"`
	Range    *Range        `json:"range,omitempty"`
}

type CompletionItem struct {
	Label         string `json:"label"`
	Kind          int    `json:"kind,omitempty"`
	Detail        string `json:"detail,omitempty"`
	Documentation string `json:"documentation,omitempty"`
}

type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// Run reads JSON-RPC messages from s.in in a loop, dispatching each to handle.
// Returns nil on clean EOF (client closed the connection), or a transport error.
// s must not be nil.
func (s *Server) Run() error {
	for {
		raw, err := readMessage(s.in)
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}

		var msg inboundMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			s.logger.Printf("invalid JSON-RPC payload: %v", err)
			continue
		}

		if msg.Method == "" {
			continue
		}
		if err := s.handle(msg); err != nil {
			s.logger.Printf("handle method=%s error: %v", msg.Method, err)
		}
	}
}

// handle dispatches a decoded JSON-RPC message to the appropriate handler.
// msg.ID and msg.Params are forwarded as-is without pre-validation: a nil ID
// suppresses the response (notification semantics), and malformed params cause
// the handler to return a JSON-RPC -32602 error. Notifications (ID == nil) with
// unknown methods are silently ignored. Requests with unknown methods receive a
// null result reply. s must not be nil.
func (s *Server) handle(msg inboundMessage) error {
	switch msg.Method {
	case "initialize":
		return s.handleInitialize(msg.ID)
	case "initialized":
		return nil
	case "shutdown":
		s.shuttingDown = true
		return s.reply(msg.ID, map[string]any{})
	case "exit":
		if s.shuttingDown {
			return io.EOF
		}
		return io.EOF
	case "textDocument/didOpen":
		var p didOpenParams
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		s.docs[p.TextDocument.URI] = p.TextDocument.Text
		return s.publishDiagnostics(p.TextDocument.URI)
	case "textDocument/didChange":
		var p didChangeParams
		if err := json.Unmarshal(msg.Params, &p); err != nil {
			return err
		}
		if len(p.ContentChanges) == 0 {
			return nil
		}
		s.docs[p.TextDocument.URI] = p.ContentChanges[len(p.ContentChanges)-1].Text
		return s.publishDiagnostics(p.TextDocument.URI)
	case "textDocument/completion":
		return s.handleCompletion(msg.ID, msg.Params)
	case "textDocument/hover":
		return s.handleHover(msg.ID, msg.Params)
	case "textDocument/formatting":
		return s.handleFormatting(msg.ID, msg.Params)
	case "textDocument/semanticTokens/full":
		return s.handleSemanticTokensFull(msg.ID, msg.Params)
	default:
		if msg.ID != nil {
			return s.reply(msg.ID, nil)
		}
		return nil
	}
}

// handleInitialize responds to the LSP "initialize" request with server capabilities.
// id may be nil (notification — no reply is sent in that case via s.reply).
// s must not be nil.
func (s *Server) handleInitialize(id *json.RawMessage) error {
	res := initializeResult{
		Capabilities: serverCapabilities{
			TextDocumentSync: 1,
			CompletionProvider: &completionProvider{
				ResolveProvider:   false,
				TriggerCharacters: []string{" ", "_"},
			},
			HoverProvider:      true,
			DocumentFormatting: true,
			SemanticTokensProvider: &semanticTokensOptions{
				Legend: dsllang.CollectSemanticTokenLegend(),
				Full:   true,
			},
		},
		ServerInfo: serverInfo{
			Name:    "onr-lsp",
			Version: ServerVersion,
		},
	}
	return s.reply(id, res)
}

// handleCompletion handles the "textDocument/completion" LSP request.
// id may be nil (no reply sent — notification). Malformed params return a JSON-RPC -32602 error.
func (s *Server) handleCompletion(id *json.RawMessage, params json.RawMessage) error {
	var p completionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return s.replyError(id, -32602, "invalid params for completion")
	}
	text := s.docs[p.TextDocument.URI]
	items := complete(text, p.Position)
	return s.reply(id, items)
}

// handleHover handles the "textDocument/hover" LSP request.
// id may be nil (no reply sent — notification). Malformed params return a JSON-RPC -32602 error.
// Returns null result when no hover info is available.
func (s *Server) handleHover(id *json.RawMessage, params json.RawMessage) error {
	var p hoverParams
	if err := json.Unmarshal(params, &p); err != nil {
		return s.replyError(id, -32602, "invalid params for hover")
	}
	text := s.docs[p.TextDocument.URI]
	hover, ok := dsllang.CollectHover(text, p.Position)
	if !ok {
		return s.reply(id, nil)
	}
	return s.reply(id, hover)
}

// handleSemanticTokensFull handles the "textDocument/semanticTokens/full" LSP request.
// id may be nil (no reply sent — notification). Malformed params return a JSON-RPC -32602 error.
func (s *Server) handleSemanticTokensFull(id *json.RawMessage, params json.RawMessage) error {
	var p semanticTokensParams
	if err := json.Unmarshal(params, &p); err != nil {
		return s.replyError(id, -32602, "invalid params for semantic tokens")
	}
	text := s.docs[p.TextDocument.URI]
	return s.reply(id, dsllang.CollectSemanticTokens(text))
}

// handleFormatting handles the "textDocument/formatting" LSP request.
// id may be nil (no reply sent — notification). Malformed params return a JSON-RPC -32602 error.
// Returns an empty edits list when the document is already formatted.
func (s *Server) handleFormatting(id *json.RawMessage, params json.RawMessage) error {
	var p formattingParams
	if err := json.Unmarshal(params, &p); err != nil {
		return s.replyError(id, -32602, "invalid params for formatting")
	}
	text := s.docs[p.TextDocument.URI]
	formatted := dsllang.FormatText(text, p.Options)
	if formatted == text {
		return s.reply(id, []TextEdit{})
	}
	edits := []TextEdit{
		{
			Range: Range{
				Start: Position{Line: 0, Character: 0},
				End:   dsllang.EndPosition(text),
			},
			NewText: formatted,
		},
	}
	return s.reply(id, edits)
}

// publishDiagnostics sends a "textDocument/publishDiagnostics" notification for uri.
// No-op when uri is not in s.docs. uri must be non-empty.
// s must not be nil.
func (s *Server) publishDiagnostics(uri string) error {
	text, ok := s.docs[uri]
	if !ok {
		return nil
	}
	diags := dsllang.CollectDiagnostics(uri, text)
	params := publishDiagnosticsParams{
		URI:         uri,
		Diagnostics: diags,
	}
	return s.notify("textDocument/publishDiagnostics", params)
}

// reply sends a JSON-RPC success response with the given result.
// No-op when id is nil (notification). result may be nil.
// s must not be nil.
func (s *Server) reply(id *json.RawMessage, result interface{}) error {
	if id == nil {
		return nil
	}
	var idVal interface{}
	if err := json.Unmarshal(*id, &idVal); err != nil {
		idVal = string(*id)
	}
	resp := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      idVal,
		"result":  result,
	}
	return writeMessage(s.out, resp)
}

// replyError sends a JSON-RPC error response with the given error code and message.
// No-op when id is nil (notification). code is a JSON-RPC error code; msg must be non-empty.
// s must not be nil.
func (s *Server) replyError(id *json.RawMessage, code int, msg string) error {
	if id == nil {
		return nil
	}
	var idVal interface{}
	if err := json.Unmarshal(*id, &idVal); err != nil {
		idVal = string(*id)
	}
	resp := map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      idVal,
		"error": &respError{
			Code:    code,
			Message: msg,
		},
	}
	return writeMessage(s.out, resp)
}

// notify sends a JSON-RPC notification (no ID) with the given method and params.
// method must be non-empty. params may be nil.
// s must not be nil.
func (s *Server) notify(method string, params interface{}) error {
	payload := map[string]interface{}{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}
	return writeMessage(s.out, payload)
}

// readMessage reads one LSP message from r by parsing the Content-Length header
// and reading exactly that many bytes. r must be non-nil.
// Returns io.EOF when the stream ends cleanly before the header.
func readMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(strings.ToLower(line), "content-length:") {
			v := strings.TrimSpace(line[len("content-length:"):])
			n, err := strconv.Atoi(v)
			if err != nil {
				return nil, fmt.Errorf("invalid Content-Length %q: %w", v, err)
			}
			contentLength = n
		}
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("missing Content-Length header")
	}
	buf := make([]byte, contentLength)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// writeMessage serialises payload to JSON and writes it as an LSP framed message
// (Content-Length header + blank line + body). w must be non-nil.
func writeMessage(w io.Writer, payload interface{}) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}

// complete returns LSP completion items for the given cursor position in text.
// Handles enum-argument, mode, and directive completion in that priority order.
// text may be empty. pos.Line and pos.Character must be ≥ 0.
func complete(text string, pos Position) []CompletionItem {
	line := lineAt(text, pos.Line)
	prefix := line
	if pos.Character >= 0 && pos.Character <= len(line) {
		prefix = line[:pos.Character]
	}
	block := currentCompletionBlock(text, pos)

	if dir, argPrefix, ok := enumArgCompletionPrefix(prefix, block); ok {
		values := enumValuesByDirectiveInBlock(dir, block)
		if len(values) > 0 {
			return completionItemsFromValues(values, argPrefix, dir+" value", "Built-in ONR directive value.", 12)
		}
	}

	dir, dirPrefix, ok := modeCompletionPrefix(prefix, block)
	if ok && directiveAllowedInPhase(dir, block) {
		return completionItemsFromValues(modeListByDirective(text, block, dir), dirPrefix, dir+" mode", "Built-in or user-defined ONR mapping mode.", 3)
	}

	wordPrefix := currentWordPrefix(prefix)
	dirs := directiveListByBlock(block)
	return completionItemsFromValues(dirs, wordPrefix, "directive", "ONR DSL directive.", 14)
}

func modeCompletionPrefix(linePrefix, block string) (directive string, prefix string, ok bool) {
	for _, dir := range dslspec.ModeDirectiveNamesInBlock(block) {
		if pfx, ok := directiveCompletionPrefix(linePrefix, dir); ok {
			return dir, pfx, true
		}
	}
	return "", "", false
}

func directiveCompletionPrefix(linePrefix, directive string) (string, bool) {
	idx := strings.LastIndex(linePrefix, directive)
	if idx < 0 {
		return "", false
	}
	if idx > 0 && isWordChar(linePrefix[idx-1]) {
		return "", false
	}
	after := linePrefix[idx+len(directive):]
	if after == "" {
		return "", true
	}
	if !strings.HasPrefix(after, " ") && !strings.HasPrefix(after, "\t") {
		return "", false
	}
	return strings.TrimSpace(after), true
}

func modeListByDirective(text, block, directive string) []string {
	values := append([]string(nil), dslspec.ModesByDirectiveInBlock(directive, block)...)
	modeBlock := dslspec.DirectiveModeRegistryBlockInBlock(directive, block)
	if modeBlock == "" {
		return values
	}
	values = append(values, collectNamedModeBlocks(text, modeBlock)...)
	return dedupeSortedStrings(values)
}

func enumValuesByDirectiveInBlock(directive, block string) []string {
	return dslspec.DirectiveArgEnumValuesInBlock(directive, block, 0)
}

func directiveAllowedInPhase(directive, phase string) bool {
	allowed := dslspec.DirectiveAllowedBlocks(directive)
	if len(allowed) == 0 {
		return true
	}
	for _, block := range allowed {
		if block == phase {
			return true
		}
	}
	return false
}

func enumArgCompletionPrefix(linePrefix, block string) (directive string, prefix string, ok bool) {
	for _, dir := range directiveListByBlock(block) {
		if len(enumValuesByDirectiveInBlock(dir, block)) == 0 {
			continue
		}
		if pfx, ok := directiveCompletionPrefix(linePrefix, dir); ok {
			return dir, pfx, true
		}
	}
	return "", "", false
}

func currentCompletionBlock(text string, pos Position) string {
	return dsllang.CurrentBlock(text, pos)
}

func collectNamedModeBlocks(text, blockName string) []string {
	return dsllang.CollectNamedModeBlocks(text, blockName)
}

func dedupeSortedStrings(values []string) []string {
	return dsllang.DedupeSortedStrings(values)
}

func currentWordPrefix(linePrefix string) string {
	if linePrefix == "" {
		return ""
	}
	i := len(linePrefix) - 1
	for i >= 0 && isWordChar(linePrefix[i]) {
		i--
	}
	return linePrefix[i+1:]
}

func completionItemsFromValues(values []string, prefix, detail, docs string, kind int) []CompletionItem {
	if len(values) == 0 {
		return nil
	}
	items := make([]CompletionItem, 0, len(values))
	for _, v := range values {
		if prefix != "" && !strings.HasPrefix(v, prefix) {
			continue
		}
		items = append(items, CompletionItem{
			Label:         v,
			Kind:          kind,
			Detail:        detail,
			Documentation: docs,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Label < items[j].Label })
	return items
}

func directiveListByBlock(block string) []string {
	return dslspec.DirectivesByBlock(block)
}

func wordAt(text string, pos Position) string {
	line := lineAt(text, pos.Line)
	if line == "" {
		return ""
	}
	ch := pos.Character
	if ch < 0 {
		ch = 0
	}
	if ch > len(line) {
		ch = len(line)
	}
	left := ch
	for left > 0 && isWordChar(line[left-1]) {
		left--
	}
	right := ch
	for right < len(line) && isWordChar(line[right]) {
		right++
	}
	if left == right {
		return ""
	}
	return line[left:right]
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '.'
}

func lineAt(text string, line int) string {
	if line < 0 {
		return ""
	}
	lines := strings.Split(text, "\n")
	if line >= len(lines) {
		return ""
	}
	return lines[line]
}
