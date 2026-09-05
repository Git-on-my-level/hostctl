package strictjson

import "testing"

func TestAmbiguousAndTrailingDataRejected(t *testing.T) {
	for _, data := range []string{`{"claims":[],"claims":[1]}`, `{"x":{"a":1,"a":2}}`, `{} {}`, `[1,]`} {
		var v any
		if Decode([]byte(data), &v) == nil {
			t.Fatal(data)
		}
	}
	var good map[string]any
	if err := Decode([]byte(`{"claims":[],"x":{"a":1}}`), &good); err != nil {
		t.Fatal(err)
	}
}
