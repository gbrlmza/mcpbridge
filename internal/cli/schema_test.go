package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

const testSchema = `{
  "type": "object",
  "required": ["cli_command", "region"],
  "properties": {
    "cli_command": {"anyOf": [{"type": "string"}, {"type": "array", "items": {"type": "string"}}]},
    "max_results": {"anyOf": [{"type": "integer"}, {"type": "null"}], "default": null},
    "region": {"type": "string", "enum": ["us-east-1", "us-west-2"]},
    "dryRun": {"type": "boolean"},
    "ratio": {"type": "number"},
    "ids": {"type": "array", "items": {"type": "integer"}},
    "tags": {"type": "array", "items": {"type": "string"}},
    "filter": {"type": "object"},
    "json": {"type": "string"}
  }
}`

func parseSchema(t *testing.T) any {
	t.Helper()
	var s any
	if err := json.Unmarshal([]byte(testSchema), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSpecsFromSchema(t *testing.T) {
	specs := specsFromSchema(parseSchema(t))
	got := map[string]argSpec{}
	for _, s := range specs {
		got[s.Prop] = s
	}
	cases := []struct {
		prop, flag, kind string
		required         bool
	}{
		{"cli_command", "cli-command", kindJSON, true},
		{"max_results", "max-results", kindInt, false},
		{"region", "region", kindString, true},
		{"dryRun", "dry-run", kindBool, false},
		{"ratio", "ratio", kindNumber, false},
		{"ids", "ids", kindArray, false},
		{"tags", "tags", kindArray, false},
		{"filter", "filter", kindJSON, false},
		{"json", "arg-json", kindString, false},
	}
	for _, c := range cases {
		s, ok := got[c.prop]
		if !ok {
			t.Errorf("missing spec for %s", c.prop)
			continue
		}
		if s.Flag != c.flag || s.Kind != c.kind || s.Required != c.required {
			t.Errorf("%s: got flag=%s kind=%s required=%v, want %s %s %v", c.prop, s.Flag, s.Kind, s.Required, c.flag, c.kind, c.required)
		}
	}
	if !reflect.DeepEqual(got["region"].Enum, []string{"us-east-1", "us-west-2"}) {
		t.Errorf("region enum = %v", got["region"].Enum)
	}
}

func newFlags(t *testing.T, specs []argSpec, args ...string) *pflag.FlagSet {
	t.Helper()
	fs := pflag.NewFlagSet("test", pflag.ContinueOnError)
	registerFlags(fs, specs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return fs
}

func TestCollectArgs(t *testing.T) {
	specs := specsFromSchema(parseSchema(t))
	fs := newFlags(t, specs,
		"--cli-command", "aws s3 ls",
		"--region", "us-east-1",
		"--max-results", "5",
		"--dry-run",
		"--ids", "1,2", "--ids", "3",
		"--tags", "a,b", "--tags", "c",
		"--filter", `{"k":"v"}`,
		"--arg-json", "literal",
	)
	args, err := collectArgs(fs, specs, `{"ratio": 0.5, "region": "us-west-2"}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"cli_command": "aws s3 ls",
		"region":      "us-east-1", // flag overrides --json
		"max_results": int64(5),
		"dryRun":      true,
		"ratio":       0.5,
		"ids":         []any{int64(1), int64(2), int64(3)},
		"tags":        []any{"a,b", "c"},
		"filter":      map[string]any{"k": "v"},
		"json":        "literal",
	}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args =\n%#v\nwant\n%#v", args, want)
	}
}

func TestCollectArgsErrors(t *testing.T) {
	specs := specsFromSchema(parseSchema(t))

	_, err := collectArgs(newFlags(t, specs, "--region", "us-east-1"), specs, "", nil)
	if err == nil || !strings.Contains(err.Error(), "--cli-command") {
		t.Errorf("missing required: err = %v", err)
	}

	_, err = collectArgs(newFlags(t, specs, "--cli-command", "x", "--region", "mars"), specs, "", nil)
	if err == nil || !strings.Contains(err.Error(), "not one of") {
		t.Errorf("bad enum: err = %v", err)
	}

	_, err = collectArgs(newFlags(t, specs), specs, "[1]", nil)
	if err == nil {
		t.Error("non-object --json: want error")
	}

	args, err := collectArgs(newFlags(t, specs), specs, "@-", strings.NewReader(`{"cli_command":"a","region":"us-west-2"}`))
	if err != nil || args["cli_command"] != "a" {
		t.Errorf("stdin json: args=%v err=%v", args, err)
	}
}

func TestCollectArgsFromFiles(t *testing.T) {
	specs := specsFromSchema(parseSchema(t))
	file := filepath.Join(t.TempDir(), "cmd.txt")
	if err := os.WriteFile(file, []byte("aws s3 ls \"$x\" `y`\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	args, err := collectArgs(newFlags(t, specs, "--cli-command", "@"+file, "--region", "@-", "--arg-json", "@@me"),
		specs, "", strings.NewReader("us-west-2\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"cli_command": "aws s3 ls \"$x\" `y`", "region": "us-west-2", "json": "@me"}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("args = %#v, want %#v", args, want)
	}

	_, err = collectArgs(newFlags(t, specs, "--cli-command", "@-", "--region", "us-east-1"),
		specs, "@-", strings.NewReader(`{}`))
	if err == nil || !strings.Contains(err.Error(), "already used by --json") {
		t.Errorf("stdin twice: err = %v", err)
	}

	_, err = collectArgs(newFlags(t, specs, "--cli-command", "@/does/not/exist", "--region", "us-east-1"), specs, "", nil)
	if err == nil || !strings.Contains(err.Error(), "@@") {
		t.Errorf("missing file: err = %v", err)
	}
}

func TestKebab(t *testing.T) {
	for in, want := range map[string]string{
		"cli_command":   "cli-command",
		"dryRun":        "dry-run",
		"datasourceUID": "datasource-uid",
		"HTTPMethod":    "http-method",
		"simple":        "simple",
		"page2Token":    "page2-token",
	} {
		if got := kebab(in); got != want {
			t.Errorf("kebab(%q) = %q, want %q", in, got, want)
		}
	}
}
