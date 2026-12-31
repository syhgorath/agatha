package fs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/syhgorath/agatha/internal/llm"
	"github.com/syhgorath/agatha/internal/security"
)

// readOnly, salt okunur araçların ortak değerlendirmesidir: onay gerekmez.
var readOnly = security.Assessment{Decision: security.PolicyAllowed, Risk: security.RiskLow}

const (
	// MaxReadLines, aralık verilmeden okunan bir dosyadan döndürülecek en fazla
	// satırdır. Motorun çıktı kırpma eşiğiyle (memory.DefaultMaxLines) aynıdır:
	// model büyük dosyaları ortası kırpılmadan start_line ile sayfa sayfa okur.
	MaxReadLines = 200
	// MaxLineBytes, tek bir satırın kırpılmadan döndürülecek en fazla uzunluğudur.
	MaxLineBytes = 2000
	// MaxListEntries, list_dir'in döndüreceği en fazla girdi sayısıdır.
	MaxListEntries = 1000
	// binarySniffBytes, ikili dosya tespiti için incelenen bayt sayısıdır.
	binarySniffBytes = 8000
)

// ReadFileTool, workspace içindeki bir dosyayı satır numaralarıyla okur.
type ReadFileTool struct {
	Root string
}

func (t *ReadFileTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name: "read_file",
			Description: "Read a text file inside the workspace and return it with line numbers. " +
				"Use start_line/end_line to read part of a large file.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string", "description": "File path relative to the workspace root"},
					"start_line": map[string]any{"type": "integer", "description": "First line to return (1-based, optional)"},
					"end_line":   map[string]any{"type": "integer", "description": "Last line to return, inclusive (optional)"},
				},
				"required": []string{"path"},
			},
		},
	}
}

func (t *ReadFileTool) Assess(string) security.Assessment { return readOnly }

func (t *ReadFileTool) Execute(_ context.Context, argsJSON string) (string, error) {
	var args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("INVALID_ARGS: %w", err)
	}
	if args.Path == "" {
		return "", fmt.Errorf("INVALID_ARGS: path is required")
	}
	if args.StartLine < 0 || args.EndLine < 0 || (args.EndLine > 0 && args.StartLine > args.EndLine) {
		return "", fmt.Errorf("INVALID_ARGS: invalid line range %d-%d", args.StartLine, args.EndLine)
	}

	path, err := ResolveInRoot(t.Root, args.Path)
	if errors.Is(err, ErrNotFound) && !strings.Contains(err.Error(), "; did you mean") {
		return "", fmt.Errorf("%w%s", err, nearbyFiles(t.Root, args.Path))
	}
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", pathError(args.Path, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", pathError(args.Path, err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("INVALID_ARGS: %s is a directory, use list_dir", args.Path)
	}

	br := bufio.NewReader(f)
	if head, _ := br.Peek(binarySniffBytes); bytes.IndexByte(head, 0) >= 0 {
		return fmt.Sprintf("(%s ikili bir dosya; içeriği gösterilmedi, boyut %d bayt)\n", args.Path, info.Size()), nil
	}

	start := max(args.StartLine, 1)
	end := args.EndLine
	limited := false
	if end == 0 {
		end = start + MaxReadLines - 1
		limited = true
	}

	var b strings.Builder
	lineNum := 0
	expanded := false
	for {
		line, err := br.ReadString('\n')
		if line == "" && err != nil {
			if err != io.EOF {
				return "", pathError(args.Path, err)
			}
			break
		}
		lineNum++
		if lineNum >= start && lineNum <= end {
			line = strings.TrimRight(line, "\r\n")
			if shown := ExpandIndent(line); shown != line {
				line, expanded = shown, true
			}
			if len(line) > MaxLineBytes {
				line = line[:MaxLineBytes] + " …(satır kırpıldı)"
			}
			fmt.Fprintf(&b, "%4d | %s\n", lineNum, line)
		}
		if err == io.EOF {
			break
		}
	}

	if expanded {
		fmt.Fprintf(&b, "(satır başındaki tablar %d boşluk olarak gösterildi; edit_file'da girintiyi böyle boşlukla yazın, dosyanın kendi biçimine çevrilir)\n", TabWidth)
	}
	if limited && lineNum > end {
		fmt.Fprintf(&b, "(toplam %d satır; ilk %d satır gösterildi, devamı için start_line kullanın)\n", lineNum, end)
	} else {
		fmt.Fprintf(&b, "(toplam %d satır)\n", lineNum)
	}
	return b.String(), nil
}

// ListDirTool, workspace içindeki bir dizinin girdilerini listeler.
type ListDirTool struct {
	Root string
}

func (t *ListDirTool) Definition() llm.ToolDef {
	return llm.ToolDef{
		Type: "function",
		Function: llm.FunctionDef{
			Name:        "list_dir",
			Description: "List files and directories inside a workspace directory. Directories end with '/'.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string", "description": "Directory path relative to the workspace root (default: \".\")"},
				},
			},
		},
	}
}

func (t *ListDirTool) Assess(string) security.Assessment { return readOnly }

func (t *ListDirTool) Execute(_ context.Context, argsJSON string) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if strings.TrimSpace(argsJSON) != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return "", fmt.Errorf("INVALID_ARGS: %w", err)
		}
	}
	if args.Path == "" {
		args.Path = "."
	}

	path, err := ResolveInRoot(t.Root, args.Path)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", pathError(args.Path, err)
	}
	if len(entries) == 0 {
		return "(boş dizin)\n", nil
	}

	var b strings.Builder
	for i, e := range entries {
		if i == MaxListEntries {
			fmt.Fprintf(&b, "(… %d girdi daha gösterilmedi)\n", len(entries)-MaxListEntries)
			break
		}
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		b.WriteString(name + "\n")
	}
	return b.String(), nil
}
