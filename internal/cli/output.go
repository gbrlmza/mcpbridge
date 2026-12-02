package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/itchyny/gojq"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultSpillBytes = 20000
	spillPreviewBytes = 2000
)

// outputOpts controls how a tool result is printed.
type outputOpts struct {
	raw     bool
	jq      *gojq.Code
	noSpill bool
}

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
}

// compileJQ parses a --jq expression; an empty one means no filter.
func compileJQ(expr string) (*gojq.Code, error) {
	if expr == "" {
		return nil, nil
	}
	q, err := gojq.Parse(expr)
	if err != nil {
		return nil, fmt.Errorf("--jq: %w", err)
	}
	code, err := gojq.Compile(q)
	if err != nil {
		return nil, fmt.Errorf("--jq: %w", err)
	}
	return code, nil
}

// writeResult renders a tool result, applies --jq, and spills large output
// to a temp file when stdout goes straight to a reader.
func (a *app) writeResult(res *mcp.CallToolResult, name string, o outputOpts) error {
	var buf bytes.Buffer
	if o.jq != nil && !res.IsError {
		if err := runJQ(&buf, o.jq, res, o.raw); err != nil {
			return err
		}
		if buf.Len() == 0 {
			fmt.Fprintf(a.stderr, "note: --jq produced no output; input shape: %s\n", inputShapes(res, o.raw))
		}
	} else if err := printResult(&buf, res, o.raw); err != nil {
		return err
	}
	limit := spillLimit()
	if o.noSpill || limit <= 0 || buf.Len() <= limit || !isDirectReader(a.stdout) {
		_, err := a.stdout.Write(buf.Bytes())
		return err
	}
	path, err := spill(name, buf.Bytes())
	if err != nil {
		fmt.Fprintln(a.stderr, "warning: could not save large output:", err)
		_, err := a.stdout.Write(buf.Bytes())
		return err
	}
	_, err = io.WriteString(a.stdout, spillNotice(path, buf.Bytes()))
	return err
}

// printResult prints text content as-is and structured content as JSON.
func printResult(w io.Writer, res *mcp.CallToolResult, raw bool) error {
	if raw {
		return printJSON(w, res)
	}
	if len(res.Content) == 0 && res.StructuredContent != nil {
		return printJSON(w, res.StructuredContent)
	}
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			fmt.Fprintln(w, c.Text)
		case *mcp.ImageContent:
			fmt.Fprintf(w, "[image %s, %d bytes]\n", c.MIMEType, len(c.Data))
		case *mcp.AudioContent:
			fmt.Fprintf(w, "[audio %s, %d bytes]\n", c.MIMEType, len(c.Data))
		case *mcp.ResourceLink:
			fmt.Fprintf(w, "[resource %s %s]\n", c.Name, c.URI)
		case *mcp.EmbeddedResource:
			if c.Resource != nil && c.Resource.Text != "" {
				fmt.Fprintln(w, c.Resource.Text)
			} else if err := printJSON(w, c); err != nil {
				return err
			}
		default:
			if err := printJSON(w, c); err != nil {
				return err
			}
		}
	}
	return nil
}

// jqInputs returns the JSON values --jq runs on: the whole result with --raw,
// structured content when there is no content, otherwise each JSON value in
// the text content.
func jqInputs(res *mcp.CallToolResult, raw bool) ([]any, error) {
	var data []byte
	switch {
	case raw:
		b, err := json.Marshal(res)
		if err != nil {
			return nil, err
		}
		data = b
	case len(res.Content) == 0 && res.StructuredContent != nil:
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			return nil, err
		}
		data = b
	default:
		var texts []string
		for _, c := range res.Content {
			if t, ok := c.(*mcp.TextContent); ok {
				texts = append(texts, t.Text)
			}
		}
		data = []byte(strings.Join(texts, "\n"))
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out []any
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("--jq: tool output is not JSON (%v); rerun without --jq", err)
		}
		out = append(out, normalizeNumbers(v))
	}
	return out, nil
}

// normalizeNumbers turns json.Number into int or float64, which gojq needs.
func normalizeNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := strconv.Atoi(x.String()); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	case map[string]any:
		for k, e := range x {
			x[k] = normalizeNumbers(e)
		}
	case []any:
		for i, e := range x {
			x[i] = normalizeNumbers(e)
		}
	}
	return v
}

// runJQ prints each jq result on its own line: strings raw, everything else
// as compact JSON.
func runJQ(w io.Writer, code *gojq.Code, res *mcp.CallToolResult, raw bool) error {
	inputs, err := jqInputs(res, raw)
	if err != nil {
		return err
	}
	for _, in := range inputs {
		iter := code.Run(in)
		for {
			v, ok := iter.Next()
			if !ok {
				break
			}
			if err, ok := v.(error); ok {
				var halt *gojq.HaltError
				if errors.As(err, &halt) && halt.Value() == nil {
					break
				}
				return fmt.Errorf("--jq: %w\ninput shape: %s", err, shape(in, 3))
			}
			if s, ok := v.(string); ok {
				fmt.Fprintln(w, s)
				continue
			}
			var b bytes.Buffer
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(v); err != nil {
				return err
			}
			w.Write(b.Bytes())
		}
	}
	return nil
}

func inputShapes(res *mcp.CallToolResult, raw bool) string {
	inputs, err := jqInputs(res, raw)
	if err != nil || len(inputs) == 0 {
		return "no JSON values"
	}
	shapes := make([]string, len(inputs))
	for i, in := range inputs {
		shapes[i] = shape(in, 3)
	}
	return strings.Join(shapes, "; ")
}

// spillLimit is the output size above which results are saved to a file.
func spillLimit() int {
	if v := os.Getenv("MCPBRIDGE_SPILL_BYTES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return defaultSpillBytes
}

// isDirectReader reports whether w is a terminal or a socket, i.e. read by a
// person or an agent harness. Pipes and files are never spilled so that
// "| jq" and "> out.json" always get the full output.
func isDirectReader(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	m := fi.Mode()
	return m&os.ModeCharDevice != 0 || m&os.ModeSocket != 0
}

func spill(name string, data []byte) (string, error) {
	dir := filepath.Join(os.TempDir(), "mcpbridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	ext := ".txt"
	if json.Valid(data) {
		ext = ".json"
	}
	f, err := os.CreateTemp(dir, sanitizeName(name)+"-*"+ext)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		return "", err
	}
	return f.Name(), nil
}

func sanitizeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, s)
}

func spillNotice(path string, data []byte) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[output is %s, %d lines; full output saved to %s]\n", humanSize(len(data)), bytes.Count(data, []byte("\n")), path)
	var v any
	if json.Unmarshal(data, &v) == nil {
		fmt.Fprintf(&b, "[JSON shape: %s]\n", shape(v, 3))
	}
	fmt.Fprintf(&b, "[preview, first %s; query the file with jq or rerun with --jq]\n", humanSize(spillPreviewBytes))
	preview := data[:spillPreviewBytes]
	for len(preview) > 0 && !utf8.Valid(preview) {
		preview = preview[:len(preview)-1]
	}
	b.Write(preview)
	b.WriteString("…\n")
	return b.String()
}

// shape summarizes a JSON value's structure, descending depth object levels.
// Arrays are summarized by their first element and don't use up a level.
func shape(v any, depth int) string {
	switch x := v.(type) {
	case map[string]any:
		if depth <= 0 || len(x) == 0 {
			return fmt.Sprintf("object(%d keys)", len(x))
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		const maxKeys = 12
		parts := make([]string, 0, min(len(keys), maxKeys)+1)
		for i, k := range keys {
			if i == maxKeys {
				parts = append(parts, fmt.Sprintf("… %d more", len(keys)-maxKeys))
				break
			}
			parts = append(parts, k+": "+shape(x[k], depth-1))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case []any:
		if len(x) == 0 {
			return "array[0]"
		}
		return fmt.Sprintf("array[%d] of %s", len(x), shape(x[0], depth))
	case string:
		return "string"
	case float64, int:
		return "number"
	case bool:
		return "boolean"
	case nil:
		return "null"
	}
	return fmt.Sprintf("%T", v)
}

func humanSize(n int) string {
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1000)
}
