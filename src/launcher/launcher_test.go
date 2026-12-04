package main

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestTransformEntrypointOwnsImportsAndStartup(t *testing.T) {
	source := []byte(`package main
func BuildBot() (*llgo.Bot, error) {
	return llgo.New(llgo.Config{Token: os.Getenv("TELEGRAM_BOT_TOKEN")}, llgo.Router())
}
`)
	transformed, err := transformEntrypoint("main.go", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "main.go", transformed, 0); err != nil {
		t.Fatalf("launcher output is not valid Go: %v", err)
	}
	text := string(transformed)
	for _, required := range []string{"\"context\"", "\"os\"", "github.com/ll-tg/ll-go", "func main()", "llgo.Run(context.Background(), bot)"} {
		if !strings.Contains(text, required) {
			t.Errorf("launcher output missing %q", required)
		}
	}
}

func TestTransformEntrypointInjectsTimeForWebhookDedupeTTL(t *testing.T) {
	source := []byte(`package main
func BuildBot() (*llgo.Bot, error) {
	ttl, _ := time.ParseDuration(os.Getenv("LLGO_WEBHOOK_DEDUPE_TTL"))
	return llgo.New(llgo.Config{Token: "token", WebhookDedupeTTL: ttl}, llgo.Router())
}
`)
	transformed, err := transformEntrypoint("main.go", source)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(transformed), `"time"`) || !strings.Contains(string(transformed), "WebhookDedupeTTL") {
		t.Fatalf("transformed entrypoint omitted time or dedupe TTL config:\n%s", transformed)
	}
}

func TestTransformEntrypointPreservesThirdPartyImports(t *testing.T) {
	source := []byte(`package main
import (
	"fmt"
	"github.com/example/slug"
)
func BuildBot() (*llgo.Bot, error) {
	_ = fmt.Sprint(slug.Make("Hello World"))
	return llgo.New(llgo.Config{}, llgo.Router())
}
`)
	transformed, err := transformEntrypoint("main.go", source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "main.go", transformed, 0); err != nil {
		t.Fatalf("launcher output is not valid Go: %v", err)
	}
	text := string(transformed)
	if strings.Count(text, `"fmt"`) != 1 || !strings.Contains(text, `"github.com/example/slug"`) {
		t.Fatalf("explicit imports were not preserved without duplication:\n%s", text)
	}
}

func TestSingleFileShortestSourceNeedsNoGoBoilerplate(t *testing.T) {
	source := []byte("\n// a source-only bot\n/start \"Ready\"\n")
	if !isShortestSyntaxSource(source) {
		t.Fatal("single-file shortest syntax was not recognized")
	}
	generated := shortestRunnerSource(source, nil)
	if _, err := parser.ParseFile(token.NewFileSet(), "generated.go", generated, 0); err != nil {
		t.Fatalf("generated DSL runner is not valid Go: %v", err)
	}
	if !strings.Contains(string(generated), "llgo.Run(context.Background(), bot)") {
		t.Fatal("generated DSL runner does not start the bot")
	}
	for _, setting := range []string{"TELEGRAM_WEBHOOK_SECRET", "LLGO_MODE", "LLGO_WEBHOOK_PATH", "LLGO_SPOOL_PATH", "LLGO_POLLING_OFFSET_PATH", "LLGO_TLS_CERT", "LLGO_MTLS"} {
		if !strings.Contains(string(generated), setting) {
			t.Errorf("generated DSL runner is missing environment setting %q", setting)
		}
	}
}
