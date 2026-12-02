package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func textResult(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func TestWriteResultJQ(t *testing.T) {
	code, err := compileJQ(`.data | sort_by(-.value)[] | "\(.value) \(.labels.svc)", .labels`)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	a := &app{stdout: &out, stderr: io.Discard}
	res := textResult(`{"data":[{"value":1,"labels":{"svc":"a"}},{"value":3,"labels":{"svc":"b"}}]}`)
	if err := a.writeResult(res, "s-t", outputOpts{jq: code}); err != nil {
		t.Fatal(err)
	}
	want := "3 b\n{\"svc\":\"b\"}\n1 a\n{\"svc\":\"a\"}\n"
	if out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

func TestWriteResultJQErrors(t *testing.T) {
	if _, err := compileJQ(".data["); err == nil {
		t.Error("bad expression: want error")
	}
	code, _ := compileJQ(".x")
	a := &app{stdout: io.Discard, stderr: io.Discard}
	err := a.writeResult(textResult("plain text"), "s-t", outputOpts{jq: code})
	if err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Errorf("non-JSON output: err = %v", err)
	}

	var out bytes.Buffer
	a.stdout = &out
	res := textResult("boom: not json")
	res.IsError = true
	if err := a.writeResult(res, "s-t", outputOpts{jq: code}); err != nil || out.String() != "boom: not json\n" {
		t.Errorf("isError result should print unfiltered: out=%q err=%v", out.String(), err)
	}
}

func TestWriteResultJQShapeHints(t *testing.T) {
	res := textResult(`{"data":[{"values":[{"timestamp":"1","value":2}]}]}`)
	const wantShape = "{data: array[1] of {values: array[1] of {timestamp: string, value: number}}}"

	code, _ := compileJQ(`.data[] | .values[] | .[1]`)
	a := &app{stdout: io.Discard, stderr: io.Discard}
	err := a.writeResult(res, "s-t", outputOpts{jq: code})
	if err == nil || !strings.Contains(err.Error(), "input shape: "+wantShape) {
		t.Errorf("runtime error should include the input shape: %v", err)
	}

	code, _ = compileJQ(`.data[] | select(.missing)`)
	var stderr bytes.Buffer
	a = &app{stdout: io.Discard, stderr: &stderr}
	if err := a.writeResult(res, "s-t", outputOpts{jq: code}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "--jq produced no output; input shape: "+wantShape) {
		t.Errorf("empty output note = %q", stderr.String())
	}
}

func TestTimeoutHint(t *testing.T) {
	a := &app{timeout: time.Minute}
	base := errors.New("calling tool: context deadline exceeded")

	if got := a.timeoutHint(context.Background(), base); got != base {
		t.Errorf("live context: got %v, want the error unchanged", got)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	got := a.timeoutHint(ctx, base)
	if !errors.Is(got, base) || !strings.Contains(got.Error(), "--timeout 1m0s reached") {
		t.Errorf("expired context: got %v", got)
	}
}

func TestWriteResultSpill(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("MCPBRIDGE_SPILL_BYTES", "100")
	big := `{"data":[` + strings.Repeat(`{"value":1,"labels":{"svc":"a"}},`, 200) + `{"value":2}]}`

	// Buffers stand in for pipes and files: never spilled.
	var buf bytes.Buffer
	a := &app{stdout: &buf, stderr: io.Discard}
	if err := a.writeResult(textResult(big), "s-t", outputOpts{}); err != nil {
		t.Fatal(err)
	}
	if buf.String() != big+"\n" {
		t.Error("non-reader stdout should get the full output")
	}

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Skip("socketpair:", err)
	}
	w, r := os.NewFile(uintptr(fds[0]), "w"), os.NewFile(uintptr(fds[1]), "r")
	defer r.Close()
	a.stdout = w
	if err := a.writeResult(textResult(big), "grafana-query/loki", outputOpts{}); err != nil {
		t.Fatal(err)
	}
	w.Close()
	got, _ := io.ReadAll(r)
	notice := string(got)
	if !strings.Contains(notice, ", 1 lines; full output saved to") || !strings.Contains(notice, "JSON shape: {data: array[201] of {labels: {svc: string}, value: number}}") {
		t.Errorf("notice missing shape:\n%s", notice)
	}
	_, after, ok := strings.Cut(notice, "full output saved to ")
	path, _, _ := strings.Cut(after, "]")
	if !ok || !strings.Contains(path, "grafana-query_loki-") || !strings.HasSuffix(path, ".json") {
		t.Fatalf("bad spill path in notice:\n%s", notice)
	}
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != big+"\n" {
		t.Errorf("spilled file = %q, err = %v", saved, err)
	}
}
