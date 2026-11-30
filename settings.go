package jobstore

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/kayushkin/llm-bridge/msg"
	"github.com/kayushkin/llm-bridge/servicesettings"
)

// ServiceName is this service's name in its own settings description, as
// healthcheck and the repo know it.
const ServiceName = "job-store"

// OwnedEnvironmentVariablePrefix is the prefix of the variables that are this
// service's alone. A set variable carrying it that SettingDefinitions does not
// declare stops the service from starting: it is a misspelling or a leftover,
// and either way someone believes it does something.
const OwnedEnvironmentVariablePrefix = "JOB_STORE_"

// Keys of the settings, as GET /settings names them.
const (
	SettingListenAddress      = "listen_address"
	SettingDataDirectory      = "data_directory"
	SettingNoteboardURL       = "noteboard_url"
	SettingLLMBridgeURL       = "llm_bridge_url"
	SettingLLMBridgeTokenFile = "llm_bridge_token_file"
)

// DefaultListenAddress is where the service listens with nothing set.
const DefaultListenAddress = ":8311"

// SettingDefinitions declares every environment variable this process reads,
// once. The command reads its configuration from it; GET /settings describes
// the service from it; and a test holds every os.Getenv in the repo to it, so
// a variable cannot be read without being declared here.
//
// Nothing here is Editable, and nothing may become so while the service has no
// operator gate: GET /settings is as open as every other route.
func SettingDefinitions() []servicesettings.Definition {
	return []servicesettings.Definition{
		{Key: SettingListenAddress, EnvironmentVariable: "JOB_STORE_ADDR", Kind: msg.ServiceSettingKindWiring, ValueType: msg.ServiceSettingValueTypeString, Default: DefaultListenAddress,
			Description: "The address the HTTP server listens on. Changing it moves the service, so everything that calls it must be told the new address."},
		{Key: SettingDataDirectory, EnvironmentVariable: "JOB_STORE_DATA_DIR", Kind: msg.ServiceSettingKindPath, ValueType: msg.ServiceSettingValueTypeString, Default: DefaultDataDir(),
			Description: "The directory that holds job-store.db. Changing it starts the service on whatever database is there, or an empty one; the old listings and applications stay where they were."},
		{Key: SettingNoteboardURL, EnvironmentVariable: "NOTEBOARD_URL", Kind: msg.ServiceSettingKindWiring, ValueType: msg.ServiceSettingValueTypeString, Default: DefaultNoteboardURL,
			Description: "Where noteboard answers. Application tasks are noteboard todos, read and created there on every request; a wrong address makes the task routes answer 502 and leaves the rest of the service working. Must be unset when JOB_STORE_LLM_BRIDGE_URL is set."},
		{Key: SettingLLMBridgeURL, EnvironmentVariable: "JOB_STORE_LLM_BRIDGE_URL", Kind: msg.ServiceSettingKindWiring, ValueType: msg.ServiceSettingValueTypeString,
			Description: "Where llm-bridge-server answers, once it holds noteboard's todos as issues. Set, application tasks are read and created at its /issues/items as the service principal of JOB_STORE_LLM_BRIDGE_TOKEN_FILE, and NOTEBOARD_URL must be unset. Unset, they are read and created at NOTEBOARD_URL with no credential."},
		{Key: SettingLLMBridgeTokenFile, EnvironmentVariable: "JOB_STORE_LLM_BRIDGE_TOKEN_FILE", Kind: msg.ServiceSettingKindPath, ValueType: msg.ServiceSettingValueTypeString,
			Description: "A host-local file, mode 600, whose LLM_BRIDGE_SERVICE_PRINCIPAL_TOKEN line is the token of job-store's service principal in llm-bridge-server, an administrator, because /issues/items is an operator route. Read once at start. Required when JOB_STORE_LLM_BRIDGE_URL is set, and refused without it."},
	}
}

// NewSettingsRegistry reads this service's settings from environment. It fails
// on a value that does not parse and on a set JOB_STORE_ variable nobody
// declared.
func NewSettingsRegistry(environment servicesettings.Environment) (*servicesettings.Registry, error) {
	return servicesettings.New(ServiceName, []string{OwnedEnvironmentVariablePrefix}, SettingDefinitions(), environment)
}

// RegisterSettingsHandler serves the registry at GET /settings, the way every
// service serves its settings. PUT /settings/{key} is not mounted: no setting
// is Editable, so there is nothing a write could change.
func RegisterSettingsHandler(mux *http.ServeMux, registry *servicesettings.Registry) {
	mux.Handle("GET /settings", servicesettings.Handler(registry, "/settings"))
}

// NoteboardClientFromSettings is the client for application tasks the settings
// name: noteboard at NOTEBOARD_URL, or llm-bridge-server at
// JOB_STORE_LLM_BRIDGE_URL with the token from JOB_STORE_LLM_BRIDGE_TOKEN_FILE.
// Any mix that would leave a setting ignored, or call the bridge with no
// usable token, is an error, and the service refuses to start on it.
func NoteboardClientFromSettings(registry *servicesettings.Registry) (*NoteboardClient, error) {
	bridgeURL := registry.String(SettingLLMBridgeURL)
	tokenFile := registry.String(SettingLLMBridgeTokenFile)
	if bridgeURL == "" {
		if tokenFile != "" {
			return nil, fmt.Errorf("JOB_STORE_LLM_BRIDGE_TOKEN_FILE is set and JOB_STORE_LLM_BRIDGE_URL is not, so the token would be ignored: set both or neither")
		}
		return NewNoteboardClient(registry.String(SettingNoteboardURL)), nil
	}
	for _, setting := range registry.Describe().Settings {
		if setting.Key == SettingNoteboardURL && setting.Source == msg.ServiceSettingSourceEnvironment {
			return nil, fmt.Errorf("JOB_STORE_LLM_BRIDGE_URL is set, so the todos are read through the bridge, and NOTEBOARD_URL is set too, which would be ignored: unset it")
		}
	}
	if tokenFile == "" {
		return nil, fmt.Errorf("JOB_STORE_LLM_BRIDGE_URL is set and JOB_STORE_LLM_BRIDGE_TOKEN_FILE is not: the bridge answers /issues/items only to a credential")
	}
	token, err := readBridgeTokenFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("JOB_STORE_LLM_BRIDGE_TOKEN_FILE: %w", err)
	}
	return NewBridgeNoteboardClient(bridgeURL, token), nil
}

// bridgeTokenFileVariable is the line of a token file that holds the token;
// the landing writes each service principal's file with it.
const bridgeTokenFileVariable = "LLM_BRIDGE_SERVICE_PRINCIPAL_TOKEN"

// readBridgeTokenFile reads the token from path. A file anyone but its owner
// may read, a file with no such line, and an empty token are errors.
func readBridgeTokenFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s has mode %v; it holds a secret and must be readable by its owner only (chmod 600)", path, info.Mode().Perm())
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		name, value, found := strings.Cut(strings.TrimSpace(scanner.Text()), "=")
		if !found || strings.TrimSpace(name) != bridgeTokenFileVariable {
			continue
		}
		token := strings.Trim(strings.TrimSpace(value), `"'`)
		if token == "" {
			return "", fmt.Errorf("%s sets %s to nothing", path, bridgeTokenFileVariable)
		}
		return token, nil
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return "", fmt.Errorf("%s has no %s line", path, bridgeTokenFileVariable)
}
