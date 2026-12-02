package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(v)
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
