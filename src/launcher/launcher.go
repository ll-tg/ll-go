package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

const runtimeImport = "github.com/ll-tg/ll-go"

const launcherMain = `
func main() {
	err := func() error {
		bot, err := BuildBot()
		if err != nil {
			return err
		}
		defer bot.Close()
		return llgo.Run(context.Background(), bot)
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

type injectedImport struct {
	name string
	path string
}

var supportedImports = map[string]string{
	"context": "context",
	"fmt":     "fmt",
	"os":      "os",
	"strconv": "strconv",
	"time":    "time",
	"llgo":    runtimeImport,
}

func main() {
	path := ""
	var grants []string
	for i := 1; i < len(os.Args); i++ {
		arg := os.Args[i]
		if arg == "--allow-block" {
			if i+1 >= len(os.Args) {
				fmt.Fprintln(os.Stderr, "--allow-block requires LANG:NAME")
				os.Exit(2)
			}
			i++
			grants = append(grants, os.Args[i])
			continue
		}
		if strings.HasPrefix(arg, "--allow-block=") {
			grants = append(grants, strings.TrimPrefix(arg, "--allow-block="))
			continue
		}
		if strings.HasPrefix(arg, "-") || path != "" {
			fmt.Fprintln(os.Stderr, "usage: ll-go [--allow-block LANG:NAME] <main.go|bot.go>")
			os.Exit(2)
		}
		path = arg
	}
	if path == "" {
		fmt.Fprintln(os.Stderr, "usage: ll-go [--allow-block LANG:NAME] <main.go|bot.go>")
		os.Exit(2)
	}
	if err := runEntrypoint(path, grants...); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		os.Exit(2)
	}
}

func runEntrypoint(path string, allowBlocks ...string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve entrypoint: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("entrypoint: %w", err)
	}
	if info.IsDir() || filepath.Ext(abs) != ".go" {
		return fmt.Errorf("entrypoint must be a Go source file: %s", path)
	}
	source, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Errorf("read entrypoint: %w", err)
	}
	if shortest, ok := namedShortestSyntaxSource(abs, source); ok {
		return runShortestSource(abs, shortest, allowBlocks)
	}
	if isShortestSyntaxSource(source) {
		return runShortestSource(abs, source, allowBlocks)
	}
	transformed, err := transformEntrypoint(abs, source)
	if err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp(filepath.Dir(abs), ".llgo-injected-")
	if err != nil {
		return fmt.Errorf("create temporary build unit: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	tmpSource := filepath.Join(tmpDir, filepath.Base(abs))
	if err := os.WriteFile(tmpSource, transformed, 0600); err != nil {
		return fmt.Errorf("write temporary build unit: %w", err)
	}

	cmd := exec.Command("go", "run", tmpSource)
	cmd.Dir = filepath.Dir(abs)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if runtime.GOOS == "windows" {
		cmd.Env = append(os.Environ(), "GO111MODULE=on")
	}
	return cmd.Run()
}

// namedShortestSyntaxSource lets repository examples remain valid Go files
// while keeping the shortest DSL import-free and directly runnable by ll-go.
// The launcher accepts a single const named LLGoShortestSyntax containing a
// raw string literal; ordinary Go entrypoints are unaffected.
func namedShortestSyntaxSource(filename string, source []byte) ([]byte, bool) {
	file, err := parser.ParseFile(token.NewFileSet(), filename, source, 0)
	if err != nil {
		return nil, false
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok.String() != "const" {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != "LLGoShortestSyntax" || len(value.Values) != 1 {
				continue
			}
			literal, ok := value.Values[0].(*ast.BasicLit)
			if !ok || literal.Kind.String() != "STRING" {
				return nil, false
			}
			decoded, err := strconv.Unquote(literal.Value)
			if err != nil {
				return nil, false
			}
			return []byte(decoded), true
		}
	}
	return nil, false
}

// transformEntrypoint turns a builder-only bot source into a runnable program.
// The user source supplies BuildBot; the launcher owns main and calls Run.
func transformEntrypoint(filename string, source []byte) ([]byte, error) {
	clean := stripBuildConstraints(source)
	file, err := parser.ParseFile(token.NewFileSet(), filename, clean, 0)
	if err != nil {
		return nil, fmt.Errorf("parse entrypoint %s: %w", filename, err)
	}

	var buildBot *ast.FuncDecl
	var hasMain bool
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		switch fn.Name.Name {
		case "BuildBot":
			buildBot = fn
		case "main":
			hasMain = true
		}
	}
	if buildBot == nil {
		return nil, fmt.Errorf("entrypoint %s must define BuildBot() (*llgo.Bot, error)", filename)
	}
	if hasMain {
		return nil, fmt.Errorf("entrypoint %s must not define main; the ll-go launcher starts the bot", filename)
	}
	if hasLifecycleStartCall(buildBot) {
		return nil, fmt.Errorf("entrypoint %s must not start the bot in BuildBot; the ll-go launcher calls llgo.Run", filename)
	}

	withLauncher := make([]byte, 0, len(clean)+len(launcherMain))
	withLauncher = append(withLauncher, clean...)
	withLauncher = append(withLauncher, launcherMain...)
	return injectImports(filename, withLauncher)
}

func hasLifecycleStartCall(node ast.Node) bool {
	startMethods := map[string]bool{"Run": true, "Start": true, "Serve": true}
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return !found
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			found = startMethods[fn.Sel.Name]
		case *ast.Ident:
			found = startMethods[fn.Name]
		}
		return !found
	})
	return found
}

func injectImports(filename string, source []byte) ([]byte, error) {
	clean := stripBuildConstraints(source)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, clean, 0)
	if err != nil {
		return nil, fmt.Errorf("parse entrypoint %s: %w", filename, err)
	}
	used := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if ident, ok := selector.X.(*ast.Ident); ok {
			used[ident.Name] = true
		}
		return true
	})

	explicitImports := map[string]bool{}
	for _, decl := range file.Imports {
		path, err := strconv.Unquote(decl.Path.Value)
		if err != nil {
			return nil, fmt.Errorf("parse import in %s: %w", filename, err)
		}
		name := filepath.Base(path)
		if decl.Name != nil {
			if decl.Name.Name == "." || decl.Name.Name == "_" {
				continue
			}
			name = decl.Name.Name
		}
		explicitImports[name] = true
	}

	imports := make([]injectedImport, 0, len(used))
	for name, path := range supportedImports {
		if used[name] && !explicitImports[name] {
			imports = append(imports, injectedImport{name: name, path: path})
		}
	}
	if !used["llgo"] && !explicitImports["llgo"] {
		return nil, fmt.Errorf("entrypoint %s must use the injected llgo runtime API", filename)
	}
	sort.Slice(imports, func(i, j int) bool { return imports[i].name < imports[j].name })

	pkgEnd := fset.Position(file.Name.End()).Offset
	if pkgEnd < 0 || pkgEnd > len(clean) {
		return nil, fmt.Errorf("locate package declaration in %s", filename)
	}
	var b bytes.Buffer
	b.Write(clean[:pkgEnd])
	if len(imports) > 0 {
		b.WriteString("\n\nimport (\n")
		for _, imp := range imports {
			if imp.name == filepath.Base(imp.path) || imp.name == "context" || imp.name == "fmt" || imp.name == "os" || imp.name == "strconv" {
				fmt.Fprintf(&b, "\t%q\n", imp.path)
			} else {
				fmt.Fprintf(&b, "\t%s %q\n", imp.name, imp.path)
			}
		}
		b.WriteString(")\n")
	}
	b.Write(clean[pkgEnd:])
	return b.Bytes(), nil
}

func stripBuildConstraints(source []byte) []byte {
	lines := strings.Split(string(source), "\n")
	out := lines[:0]
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//go:build ") || strings.HasPrefix(trimmed, "// +build ") {
			continue
		}
		out = append(out, line)
	}
	return []byte(strings.Join(out, "\n"))
}

func isShortestSyntaxSource(source []byte) bool {
	for _, line := range strings.Split(string(source), "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "#") {
			continue
		}
		if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "@") {
			return true
		}
		fields := strings.Fields(s)
		if len(fields) > 1 && (fields[0] == "text" || shortestSourceEvent(fields[0])) {
			return true
		}
		return false
	}
	return false
}

func shortestSourceEvent(s string) bool {
	s = strings.SplitN(s, ":", 2)[0]
	switch s {
	case "message", "edited_message", "channel_post", "edited_channel_post", "business_message", "edited_business_message", "callback_query", "inline_query", "chosen_inline_result", "shipping_query", "pre_checkout_query", "my_chat_member", "chat_member", "chat_join_request", "poll", "poll_answer", "message_reaction", "message_reaction_count", "chat_boost", "removed_chat_boost", "business_connection", "purchased_paid_media", "deleted_business_messages", "guest_message", "widget_query", "shared_widget_query", "managed_bot", "subscription", "stopped_message_generation":
		return true
	}
	return false
}

func runShortestSource(filename string, source []byte, grants []string) error {
	tmpDir, err := os.MkdirTemp(filepath.Dir(filename), ".llgo-shortest-")
	if err != nil {
		return fmt.Errorf("create temporary DSL runner: %w", err)
	}
	defer os.RemoveAll(tmpDir)
	generated := shortestRunnerSource(source, grants)
	target := filepath.Join(tmpDir, "main.go")
	if err := os.WriteFile(target, generated, 0600); err != nil {
		return fmt.Errorf("write temporary DSL runner: %w", err)
	}
	cmd := exec.Command("go", "run", target)
	cmd.Dir = filepath.Dir(filename)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if runtime.GOOS == "windows" {
		cmd.Env = append(os.Environ(), "GO111MODULE=on")
	}
	return cmd.Run()
}

func shortestRunnerSource(source []byte, grants []string) []byte {
	var grantArgs strings.Builder
	for i, grant := range grants {
		if i > 0 {
			grantArgs.WriteString(",")
		}
		grantArgs.WriteString(strconv.Quote(grant))
	}
	generated := `package main
import (
 "context"
 "fmt"
 "os"
 "strconv"
 "time"
 llgo "github.com/ll-tg/ll-go"
)
const shortestSource = ` + strconv.Quote(string(source)) + `
func envInt(key string, fallback int) int {
 value := os.Getenv(key); if value == "" { return fallback }
	 n, err := strconv.Atoi(value); if err != nil { fmt.Fprintf(os.Stderr, "invalid %s: %v\n", key, err); return fallback }; return n
}
func envBool(key string) bool {
 value := os.Getenv(key); if value == "" { return false }
	 b, err := strconv.ParseBool(value); if err != nil { fmt.Fprintf(os.Stderr, "invalid %s: %v\n", key, err); return false }; return b
}
func envDuration(key string) time.Duration {
 value := os.Getenv(key); if value == "" { return 0 }
	 d, err := time.ParseDuration(value); if err != nil { fmt.Fprintf(os.Stderr, "invalid %s: %v\n", key, err); return 0 }; return d
}
func envDedupeDuration(key string) time.Duration {
 value := os.Getenv(key); if value == "" { return 0 }
 d, err := time.ParseDuration(value); if err != nil { fmt.Fprintf(os.Stderr, "invalid %s: %v\n", key, err); return -1 }; return d
}
func envDedupeCapacity(key string) int {
 value := os.Getenv(key); if value == "" { return 0 }
 n, err := strconv.Atoi(value); if err != nil { fmt.Fprintf(os.Stderr, "invalid %s: %v\n", key, err); return -1 }; return n
}
func main() {
 cfg := llgo.Config{
  Token: os.Getenv("TELEGRAM_BOT_TOKEN"), WebhookSecret: os.Getenv("TELEGRAM_WEBHOOK_SECRET"),
  Listen: os.Getenv("LLGO_LISTEN"), WebhookPath: os.Getenv("LLGO_WEBHOOK_PATH"), Mode: os.Getenv("LLGO_MODE"),
  FileRoot: os.Getenv("LLGO_FILE_ROOT"), Workers: envInt("LLGO_WORKERS", 9),
	  QueueCapacity: envInt("LLGO_QUEUE_CAPACITY", 1024), MaxRetries: envInt("LLGO_MAX_RETRIES", 5),
	  WebhookDedupeCapacity: envDedupeCapacity("LLGO_WEBHOOK_DEDUPE_CAPACITY"), WebhookDedupeTTL: envDedupeDuration("LLGO_WEBHOOK_DEDUPE_TTL"),
	  SpoolPath: os.Getenv("LLGO_SPOOL_PATH"), DeadLetterPath: os.Getenv("LLGO_DEAD_LETTER_PATH"),
  PollingOffsetPath: os.Getenv("LLGO_POLLING_OFFSET_PATH"), MetricsPath: os.Getenv("LLGO_METRICS_PATH"),
  PollingNodeID: os.Getenv("LLGO_POLLING_NODE_ID"), PollingLeasePath: os.Getenv("LLGO_POLLING_LEASE_PATH"),
  PollingLeaseTTL: envDuration("LLGO_POLLING_LEASE_TTL"), PollingLimit: envInt("LLGO_POLLING_LIMIT", 100),
  PollingTimeout: envInt("LLGO_POLLING_TIMEOUT", 25),
  TelegramRequestsPerSecond: envInt("LLGO_TELEGRAM_REQUESTS_PER_SECOND", 30),
  Telegram429MaxRetries: envInt("LLGO_TELEGRAM_429_MAX_RETRIES", 3),
  PolicyRateCapacity: envInt("LLGO_POLICY_RATE_CAPACITY", 30),
  TLSCert: os.Getenv("LLGO_TLS_CERT"), TLSKey: os.Getenv("LLGO_TLS_KEY"), TLSCA: os.Getenv("LLGO_TLS_CA"),
  MTLS: envBool("LLGO_MTLS"),
 }
 bot, err := llgo.NewShortestBot(cfg, shortestSource, ` + grantArgs.String() + `)
 if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(2) }
 defer bot.Close()
 if err := llgo.Run(context.Background(), bot); err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
}
`
	return []byte(generated)
}
