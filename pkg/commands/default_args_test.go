package commands

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Fixture components.json: one component with a method per YAIL type
// plus an option-list and an asset parameter, mirroring what the
// processor writes (HelperTest2's helper shape included).
const defaultArgsCompsJSON = `[
  {"name":"PropTest","type":"com.example.props.proptest.PropTest","iconName":"","versionName":"1.0","author":"Test","helpString":"<p>Test.</p>",
   "methods":[
     {"name":"TriggerEvent","description":"Fires.","params":[{"name":"message","type":"text"}]},
     {"name":"SetCount","description":"Sets.","params":[{"name":"count","type":"number"}]},
     {"name":"SetFlag","description":"Sets.","params":[{"name":"enabled","type":"boolean"}]},
     {"name":"SumAll","description":"Sums.","params":[{"name":"listOfInts","type":"list"}]},
     {"name":"MakeDict","description":"Makes.","params":[{"name":"data","type":"dictionary"}]},
     {"name":"MixColors","description":"Mixes.","params":[{"name":"color","type":"text","isColor":"white"}]},
     {"name":"MakeChoice","description":"Chooses.","params":[{"name":"animal","type":"text","helper":{"type":"OPTION_LIST","data":{"tag":"Animal","defaultOpt":"Giraffe","key":"Animal","options":[{"name":"Lion","deprecated":"false","description":"","value":"lion"},{"name":"Giraffe","deprecated":"false","description":"","value":"giraffe"}]}}}]},
     {"name":"PickFile","description":"Picks.","params":[{"name":"path","type":"text","helper":{"type":"ASSET","data":{"filter":[".png"]}}}]},
     {"name":"TakeComponent","description":"Takes.","params":[{"name":"c","type":"component"}]},
     {"name":"OldDefault","description":"Has one.","params":[{"name":"message","type":"text","defaultValue":"old","defaultValueType":"text"}]}
   ],
   "events":[],"blockProperties":[],"properties":[]}
]`

func readDefaultArgsParams(t *testing.T, path string) map[string]map[string]map[string]map[string]interface{} {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read components.json: %v", err)
	}
	var comps []map[string]interface{}
	if err := json.Unmarshal(data, &comps); err != nil {
		t.Fatalf("parse components.json: %v", err)
	}
	out := make(map[string]map[string]map[string]map[string]interface{})
	for _, comp := range comps {
		cName, _ := comp["name"].(string)
		out[cName] = make(map[string]map[string]map[string]interface{})
		methods, _ := comp["methods"].([]interface{})
		for _, mVal := range methods {
			m, _ := mVal.(map[string]interface{})
			mName, _ := m["name"].(string)
			out[cName][mName] = make(map[string]map[string]interface{})
			params, _ := m["params"].([]interface{})
			for _, pVal := range params {
				p, _ := pVal.(map[string]interface{})
				pName, _ := p["name"].(string)
				out[cName][mName][pName] = p
			}
		}
	}
	return out
}

func TestApplyDefaultArgsEmitsDefaults(t *testing.T) {
	path := writeComponentsJSON(t, defaultArgsCompsJSON)
	defaults := map[string]map[string]interface{}{
		"PropTest.TriggerEvent": {"message": "Hello"},
		"PropTest.SetCount":     {"count": 42},
		"PropTest.SetFlag":      {"enabled": true},
		"PropTest.SumAll":       {"listOfInts": []interface{}{1, 2, 3}},
		"PropTest.MakeDict":     {"data": map[string]interface{}{"a": 1, "b": "two"}},
		"PropTest.MixColors":    {"color": "#FF0000"},
		"PropTest.MakeChoice":   {"animal": "Lion"},
		"PropTest.PickFile":     {"path": "icon.png"},
		"PropTest.OldDefault":   {"message": "new"},
	}
	if err := applyDefaultArgs(path, defaults); err != nil {
		t.Fatalf("applyDefaultArgs failed: %v", err)
	}
	got := readDefaultArgsParams(t, path)
	want := map[string][2]string{
		"TriggerEvent.message": {"Hello", "text"},
		"SetCount.count":       {"42", "number"},
		"SetFlag.enabled":      {"true", "boolean"},
		"SumAll.listOfInts":    {"1,2,3", "list"},
		"MakeDict.data":        {"a:1,b:two", "dictionary"},
		"MixColors.color":      {"#FF0000", "color"},
		"MakeChoice.animal":    {"Lion", "text"},
		"PickFile.path":        {"icon.png", "text"},
		"OldDefault.message":   {"new", "text"},
	}
	for key, w := range want {
		parts := strings.SplitN(key, ".", 2)
		p := got["PropTest"][parts[0]][parts[1]]
		if p == nil {
			t.Fatalf("param %s missing after apply", key)
		}
		if p["defaultValue"] != w[0] || p["defaultValueType"] != w[1] {
			t.Errorf("param %s: defaultValue/defaultValueType = %v/%v, want %q/%q", key, p["defaultValue"], p["defaultValueType"], w[0], w[1])
		}
	}
	// The option-list dropdown default follows the chosen option, so
	// the block image shows it too.
	animal := got["PropTest"]["MakeChoice"]["animal"]
	helper, _ := animal["helper"].(map[string]interface{})
	helperData, _ := helper["data"].(map[string]interface{})
	if helperData["defaultOpt"] != "Lion" {
		t.Errorf("option-list defaultOpt = %v, want %q", helperData["defaultOpt"], "Lion")
	}
	// Nothing else on the component was dropped or rewritten: the
	// description, version and help text survive the round-trip.
	data, _ := os.ReadFile(path)
	var comps []map[string]interface{}
	if err := json.Unmarshal(data, &comps); err != nil {
		t.Fatalf("parse rewritten components.json: %v", err)
	}
	if len(comps) != 1 || comps[0]["versionName"] != "1.0" || comps[0]["helpString"] != "<p>Test.</p>" {
		t.Fatalf("component fields lost in rewrite: %+v", comps)
	}
}

func TestApplyDefaultArgsErrors(t *testing.T) {
	cases := []struct {
		name     string
		defaults map[string]map[string]interface{}
		wantSub  []string // every substring must appear in the error
	}{
		{"unknown component", map[string]map[string]interface{}{"Nope.TriggerEvent": {"message": "x"}}, []string{"Nope"}},
		{"unknown method", map[string]map[string]interface{}{"PropTest.Nope": {"message": "x"}}, []string{"PropTest", "Nope"}},
		{"unknown parameter", map[string]map[string]interface{}{"PropTest.TriggerEvent": {"msg": "x"}}, []string{"TriggerEvent", "msg"}},
		{"text gets number", map[string]map[string]interface{}{"PropTest.TriggerEvent": {"message": 42}}, []string{"TriggerEvent", "message", "text"}},
		{"number gets string", map[string]map[string]interface{}{"PropTest.SetCount": {"count": "many"}}, []string{"SetCount", "count", "number"}},
		{"boolean gets string", map[string]map[string]interface{}{"PropTest.SetFlag": {"enabled": "yes"}}, []string{"SetFlag", "enabled", "boolean"}},
		{"list gets string", map[string]map[string]interface{}{"PropTest.SumAll": {"listOfInts": "1,2"}}, []string{"SumAll", "listOfInts", "list"}},
		{"dictionary gets list", map[string]map[string]interface{}{"PropTest.MakeDict": {"data": []interface{}{1}}}, []string{"MakeDict", "data", "dictionary"}},
		{"component takes no default", map[string]map[string]interface{}{"PropTest.TakeComponent": {"c": "Button1"}}, []string{"TakeComponent", "c", "component"}},
		{"bad color", map[string]map[string]interface{}{"PropTest.MixColors": {"color": "red"}}, []string{"MixColors", "color"}},
		{"option not in list", map[string]map[string]interface{}{"PropTest.MakeChoice": {"animal": "Tiger"}}, []string{"MakeChoice", "animal", "Tiger"}},
		{"option gets number", map[string]map[string]interface{}{"PropTest.MakeChoice": {"animal": 3}}, []string{"MakeChoice", "animal"}},
		{"bad key", map[string]map[string]interface{}{"TriggerEvent": {"message": "x"}}, []string{"TriggerEvent"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := writeComponentsJSON(t, defaultArgsCompsJSON)
			err := applyDefaultArgs(path, tc.defaults)
			if err == nil {
				t.Fatalf("applyDefaultArgs should have failed")
			}
			for _, sub := range tc.wantSub {
				if !strings.Contains(err.Error(), sub) {
					t.Errorf("error %q must mention %q", err.Error(), sub)
				}
			}
			if !strings.Contains(err.Error(), "default_args:") {
				t.Errorf("error %q must start with the default_args: prefix", err.Error())
			}
		})
	}
}

// An empty map leaves the file byte-identical: a project without the
// key builds exactly as before.
func TestApplyDefaultArgsEmptyLeavesFileUntouched(t *testing.T) {
	path := writeComponentsJSON(t, defaultArgsCompsJSON)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := applyDefaultArgs(path, nil); err != nil {
		t.Fatalf("applyDefaultArgs(nil) failed: %v", err)
	}
	if err := applyDefaultArgs(path, map[string]map[string]interface{}{}); err != nil {
		t.Fatalf("applyDefaultArgs({}) failed: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("empty default_args rewrote components.json")
	}
}
