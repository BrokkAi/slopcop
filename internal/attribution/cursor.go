package attribution

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BrokkAi/slopcop/internal/service"
)

// CursorHarness is the harness name a session's attribution carries when it
// comes from Cursor's hooks: the Grok Build desktop app ("Agents Window"),
// formerly the Cursor editor, and the Cursor Agent CLI from before Grok Build
// replaced it with the grok TUI. They keep Cursor's hook files, events and
// payload, so the name stays.
const CursorHarness = "cursor"

// cursorSessionVariable is not a variable Cursor sets: its agent's commands
// carry nothing that names the conversation, so only its hooks, whose payload
// has conversation_id, can find it. DetectHook passes that id under this name.
const cursorSessionVariable = "SLOPCOP_CURSOR_CONVERSATION_ID"

// cursorLedgerAge is how long an edit ledger no hook has written to is kept.
const cursorLedgerAge = 30 * 24 * time.Hour

// Cursor's session records do not name the model. Its transcript
// (agent-transcripts/<id>/<id>.jsonl) holds each message's role and content
// and each tool call's name and input, but no model, effort or tool result;
// its chat store is undocumented SQLite. Every hook payload does carry the
// model: model_id, the legacy model slug, and model_params, a list of
// {id, value} that includes effort when one is set. So SlopCop's own
// afterFileEdit hook records each edit Cursor made, with the model and effort
// of the generation that made it, in a ledger of its own, and the Stop hook
// reads that ledger. afterFileEdit fires only for an edit that was written.
//
// Checked live with Cursor Agent CLI 2026.08.25: its payloads carry neither
// model_id nor model_params. afterFileEdit's model is the model's family, such
// as grok-4.7, and stop's is the model as selected, such as grok-4.7-medium.
// So the Stop hook also records the selected model, which ends the turn in
// the ledger, and the effort of the turn's edits is read from it.

// CursorEdit is the part of an afterFileEdit hook payload the ledger keeps.
type CursorEdit struct {
	ConversationID string `json:"conversation_id"`
	CursorVersion  string `json:"cursor_version"`
	// Model is the legacy slug, such as claude-opus-4-7-thinking-max, and
	// ModelID the model, such as claude-opus-4-7, when Cursor sends it.
	Model       string `json:"model"`
	ModelID     string `json:"model_id"`
	ModelParams []struct {
		ID    string          `json:"id"`
		Value json.RawMessage `json:"value"`
	} `json:"model_params"`
	FilePath string `json:"file_path"`
}

// cursorLedgerLine is one line of the ledger.
type cursorLedgerLine struct {
	Model   string `json:"model,omitempty"`
	Effort  string `json:"effort,omitempty"`
	Path    string `json:"path,omitempty"`
	Version string `json:"version,omitempty"`
	// Stop is the model the stop hook named, as selected, which ends a
	// turn.
	Stop string `json:"stop,omitempty"`
}

// cursorEfforts are the efforts a selected model's name can end in.
var cursorEfforts = map[string]bool{"minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// cursorSelectedEffort is the effort the selected model's name gives model:
// grok-4.7-medium gives grok-4.7 medium, and grok-4.7-high-fast high. A name
// that is not model's with more after it gives none.
func cursorSelectedEffort(model, selected string) string {
	rest, ok := strings.CutPrefix(selected, model+"-")
	if !ok {
		return ""
	}
	words := strings.Split(strings.TrimSuffix(rest, "-fast"), "-")
	if last := words[len(words)-1]; cursorEfforts[last] {
		return last
	}
	return ""
}

// model is the model the payload names: model_id, or the slug without it.
func (e CursorEdit) model() string {
	if id := strings.TrimSpace(e.ModelID); id != "" {
		return id
	}
	return strings.TrimSpace(e.Model)
}

// effort is the effort model_params sets, when it is a string.
func (e CursorEdit) effort() string {
	for _, param := range e.ModelParams {
		var value string
		if param.ID == "effort" && json.Unmarshal(param.Value, &value) == nil {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// cursorLedgerDir holds the ledgers, or is empty when there is no cache
// directory.
func cursorLedgerDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "slopcop", "cursor")
}

// cursorLedger is the ledger of one conversation, or empty.
func cursorLedger(conversationID string) string {
	dir := cursorLedgerDir()
	if dir == "" || !validSessionID(conversationID) {
		return ""
	}
	return filepath.Join(dir, conversationID+".jsonl")
}

func validSessionID(id string) bool {
	return sessionIDPattern.MatchString(id) && strings.Trim(id, ".") != ""
}

// RecordCursorEdit adds the edit an afterFileEdit hook reports to its
// conversation's ledger. An edit without a model or an absolute path is not
// kept.
func RecordCursorEdit(edit CursorEdit) error {
	path := cursorLedger(strings.TrimSpace(edit.ConversationID))
	model := edit.model()
	if path == "" || model == "" || !filepath.IsAbs(edit.FilePath) {
		return nil
	}
	return appendCursorLedger(path, cursorLedgerLine{Model: model, Effort: edit.effort(), Path: filepath.Clean(edit.FilePath), Version: edit.CursorVersion})
}

// RecordCursorStop ends the turn in the conversation's ledger with the model
// its stop hook names, as selected, when the turn edited something.
func RecordCursorStop(conversationID, selected string) error {
	path := cursorLedger(strings.TrimSpace(conversationID))
	selected = strings.TrimSpace(selected)
	if path == "" || selected == "" {
		return nil
	}
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	return appendCursorLedger(path, cursorLedgerLine{Stop: selected})
}

// appendCursorLedger appends one line to the ledger at path.
func appendCursorLedger(path string, entry cursorLedgerLine) error {
	line, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		pruneCursorLedgers(filepath.Dir(path), time.Now())
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	// One appending write per line keeps lines whole when Cursor runs the
	// hook for two edits at once.
	_, err = file.Write(append(line, '\n'))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

// pruneCursorLedgers removes the ledgers in dir no hook has written to for
// cursorLedgerAge. It runs when a conversation starts its ledger.
func pruneCursorLedgers(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".jsonl" {
			continue
		}
		if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > cursorLedgerAge {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
}

// cursorFrom reads the attribution of the Cursor conversation its Stop hook
// names, from the ledger SlopCop's afterFileEdit hook keeps for it.
func cursorFrom(getenv func(string) string, repoRoot, _ string) (*service.Attribution, []string) {
	conversationID := strings.TrimSpace(getenv(cursorSessionVariable))
	if !validSessionID(conversationID) {
		return nil, nil
	}
	attribution := &service.Attribution{Harness: CursorHarness, SessionID: conversationID}
	path := cursorLedger(conversationID)
	if path == "" {
		return attribution, nil
	}
	var edits []fileEdit
	// turn is where the edits of the turn not yet ended start.
	turn := 0
	readRecord(path, func(line []byte) {
		var entry cursorLedgerLine
		if json.Unmarshal(line, &entry) != nil {
			return
		}
		if entry.Stop != "" {
			for i := turn; i < len(edits); i++ {
				if edits[i].effort == "" {
					edits[i].effort = cursorSelectedEffort(edits[i].model, entry.Stop)
				}
			}
			turn = len(edits)
			return
		}
		if entry.Model == "" || entry.Path == "" {
			return
		}
		edits = append(edits, fileEdit{entry.Model, entry.Effort, entry.Path})
		if entry.Version != "" {
			attribution.HarnessVersion = entry.Version
		}
	})
	attribution.Models = models(repoRoot, edits)
	return attribution, []string{path}
}
