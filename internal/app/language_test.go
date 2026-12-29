package app

import (
	"reflect"
	"testing"

	"github.com/hypernewbie/psi/internal/config"
	"github.com/hypernewbie/psi/internal/provider"
	"github.com/hypernewbie/psi/internal/webaccess"
)

func TestLanguageToolDefinitionsPreserveSchema(t *testing.T) {
	r := &runtime{
		web: webaccess.New(testWebConfig()),
		settings: config.Settings{DefaultTools: []string{
			"read", "write", "edit", "bash", "powershell", "web_search", "fetch_content", "get_search_content",
		}},
	}
	definitions := func(language string) []provider.ToolDef {
		return append(r.selectedToolDefinitions(language), readSessionToolDefinition(language), syncboardToolDefinition(language))
	}
	english, chinese := definitions("en"), definitions("zh")
	wantNames := []string{"read", "write", "edit", "bash", "powershell", "web_search", "fetch_content", "get_search_content", "read_session", "syncboard"}
	if len(english) != len(wantNames) || len(chinese) != len(wantNames) {
		t.Fatalf("declaration counts: English=%d Chinese=%d, want %d", len(english), len(chinese), len(wantNames))
	}
	for i, name := range wantNames {
		en, zh := english[i], chinese[i]
		if en.Name != name || zh.Name != name || en.Description == "" || zh.Description == "" || en.Description == zh.Description {
			t.Fatalf("tool %d (%s) declarations lack paired descriptions: %+v, %+v", i, name, en, zh)
		}
		compareLocalizedToolSchema(t, name, en.Schema, zh.Schema)
	}
}

// compareLocalizedToolSchema compares descriptions separately, then compares
// the schema. The properties map is not itself a schema node: its keys are
// parameter names, including a possible parameter named "description".
func compareLocalizedToolSchema(t *testing.T, path string, english, chinese map[string]any) {
	t.Helper()
	enDescription, hasDescription := english["description"]
	if hasDescription {
		zhDescription, ok := chinese["description"].(string)
		if !ok || zhDescription == "" || enDescription == zhDescription {
			t.Errorf("%s: parameter description not translated: %q / %q", path, enDescription, zhDescription)
		}
		delete(english, "description")
		delete(chinese, "description")
	}
	if properties, ok := english["properties"].(map[string]any); ok {
		localizedProperties, _ := chinese["properties"].(map[string]any)
		for key, property := range properties {
			if en, ok := property.(map[string]any); ok {
				zh, _ := localizedProperties[key].(map[string]any)
				compareLocalizedToolSchema(t, path+"."+key, en, zh)
			}
		}
	}
	if en, ok := english["items"].(map[string]any); ok {
		zh, _ := chinese["items"].(map[string]any)
		compareLocalizedToolSchema(t, path+"[]", en, zh)
	}
	if !reflect.DeepEqual(english, chinese) {
		t.Errorf("%s: schema changed: English=%v Chinese=%v", path, english, chinese)
	}
}
