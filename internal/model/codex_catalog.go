package model

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/tangcent/sagitta/internal/cliint"
)

// CatalogModel is a model reported by a provider's catalog.
type CatalogModel struct {
	ID               string `json:"id"`
	Title            string `json:"title,omitempty"`
	StructuredOutput bool   `json:"structured_output"`
}

// DiscoverCodexModels reads the model picker catalog from a fresh app server.
// It does not open a thread, run tools or make a model completion.
func DiscoverCodexModels(ctx context.Context, path string) ([]CatalogModel, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "sagitta-codex-catalog-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, path, "app-server", "--listen", "stdio://", "-c", `model_provider="openai"`)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, cliint.Env(path), time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("could not start Codex App Server: %w", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	enc := json.NewEncoder(stdin)
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 32<<10), 1<<20)
	call := func(id int, method string, params, result any) error {
		if err := enc.Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			return err
		}
		for scan.Scan() {
			var msg struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(scan.Bytes(), &msg); err != nil {
				return errors.New("Codex App Server returned an invalid message")
			}
			if msg.ID == nil || *msg.ID != id {
				continue
			}
			if msg.Error != nil {
				return fmt.Errorf("Codex %s failed (code %d)", method, msg.Error.Code)
			}
			return json.Unmarshal(msg.Result, result)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := scan.Err(); err != nil {
			return err
		}
		return errors.New("Codex App Server closed before replying")
	}
	var initialized json.RawMessage
	if err := call(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "sagitta", "title": "Sagitta", "version": "1"}}, &initialized); err != nil {
		return nil, err
	}
	if err := enc.Encode(map[string]string{"method": "initialized"}); err != nil {
		return nil, err
	}

	models := []CatalogModel{}
	seenModels, seenCursors := map[string]bool{}, map[string]bool{}
	params := map[string]any{"limit": 100, "includeHidden": false}
	for id := 2; id < 22; id++ {
		var page struct {
			Models []struct {
				Model  string `json:"model"`
				Title  string `json:"displayName"`
				Hidden bool   `json:"hidden"`
			} `json:"data"`
			Next string `json:"nextCursor"`
		}
		if err := call(id, "model/list", params, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Models {
			if m.Model != "" && !m.Hidden && !seenModels[m.Model] {
				models = append(models, CatalogModel{ID: m.Model, Title: m.Title, StructuredOutput: true})
				seenModels[m.Model] = true
			}
		}
		if page.Next == "" {
			return models, nil
		}
		if seenCursors[page.Next] {
			break
		}
		seenCursors[page.Next] = true
		params["cursor"] = page.Next
	}
	return nil, errors.New("Codex model catalog did not finish paging")
}
