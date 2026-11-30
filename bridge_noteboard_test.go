package jobstore

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kayushkin/llm-bridge/servicesettings"
)

func writeBridgeTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "job-store.env")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func noteboardClientFrom(t *testing.T, variables map[string]string) (*NoteboardClient, error) {
	t.Helper()
	registry, err := NewSettingsRegistry(servicesettings.MapEnvironment(variables))
	if err != nil {
		t.Fatal(err)
	}
	return NoteboardClientFromSettings(registry)
}

func TestWithNothingSetTheTodosAreAtNoteboardWithNoCredential(t *testing.T) {
	client, err := noteboardClientFrom(t, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if client.TodoItemsURL != "http://localhost:8191/api/items" || client.BridgeToken != "" {
		t.Fatalf("client = %q with a token: %t; want http://localhost:8191/api/items and none", client.TodoItemsURL, client.BridgeToken != "")
	}
}

// A fake llm-bridge-server holding the todos as issues: it answers only the
// bearer token, and only under /issues/items.
func TestThroughTheBridgeTodosAreListedCreatedAndReadUnderIssuesWithTheToken(t *testing.T) {
	var asked []string
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		asked = append(asked, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/issues/items":
			w.Write([]byte(`[{"id":"todo-1"}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/issues/items":
			var todo NoteboardTodo
			if err := json.NewDecoder(r.Body).Decode(&todo); err != nil || todo.Type != "todo" || r.Header.Get("Content-Type") != "application/json" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"todo-2"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/issues/items/todo-1":
			w.Write([]byte(`{"id":"todo-1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer bridge.Close()

	client, err := noteboardClientFrom(t, map[string]string{
		"JOB_STORE_LLM_BRIDGE_URL":        bridge.URL + "/",
		"JOB_STORE_LLM_BRIDGE_TOKEN_FILE": writeBridgeTokenFile(t, "LLM_BRIDGE_URL=http://127.0.0.1:8160\nLLM_BRIDGE_SERVICE_PRINCIPAL_TOKEN=test-token\n", 0o600),
	})
	if err != nil {
		t.Fatal(err)
	}
	open, err := client.OpenTodoIDs()
	if err != nil || !open["todo-1"] {
		t.Fatalf("OpenTodoIDs = %v, %v", open, err)
	}
	if id, err := client.CreateTodo(NoteboardTodo{Title: "Follow up"}); err != nil || id != "todo-2" {
		t.Fatalf("CreateTodo = %q, %v", id, err)
	}
	if _, err := client.GetItem("todo-1"); err != nil {
		t.Fatal(err)
	}
	want := "GET /issues/items?type=todo&status=open&include_held=true|POST /issues/items|GET /issues/items/todo-1"
	if got := strings.Join(asked, "|"); got != want {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

func TestAMixOfBridgeSettingsThatWouldIgnoreOneRefusesToStart(t *testing.T) {
	goodFile := writeBridgeTokenFile(t, "LLM_BRIDGE_SERVICE_PRINCIPAL_TOKEN=test-token\n", 0o600)
	for name, test := range map[string]struct {
		variables map[string]string
		want      string
	}{
		"a token file and no bridge": {map[string]string{"JOB_STORE_LLM_BRIDGE_TOKEN_FILE": goodFile}, "JOB_STORE_LLM_BRIDGE_URL is not"},
		"a bridge and no token file": {map[string]string{"JOB_STORE_LLM_BRIDGE_URL": "http://127.0.0.1:8160"}, "JOB_STORE_LLM_BRIDGE_TOKEN_FILE is not"},
		"a bridge and NOTEBOARD_URL": {map[string]string{"JOB_STORE_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "JOB_STORE_LLM_BRIDGE_TOKEN_FILE": goodFile, "NOTEBOARD_URL": "http://localhost:8191"}, "NOTEBOARD_URL is set too"},
		"a file others may read":     {map[string]string{"JOB_STORE_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "JOB_STORE_LLM_BRIDGE_TOKEN_FILE": writeBridgeTokenFile(t, "LLM_BRIDGE_SERVICE_PRINCIPAL_TOKEN=test-token\n", 0o644)}, "chmod 600"},
		"a file with no token":       {map[string]string{"JOB_STORE_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "JOB_STORE_LLM_BRIDGE_TOKEN_FILE": writeBridgeTokenFile(t, "LLM_BRIDGE_SERVICE_PRINCIPAL_TOKEN=\n", 0o600)}, "to nothing"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := noteboardClientFrom(t, test.variables); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("NoteboardClientFromSettings = %v, want an error containing %q", err, test.want)
			}
		})
	}
}
