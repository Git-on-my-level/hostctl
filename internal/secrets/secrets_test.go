package secrets

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestValueCannotLeakThroughSerializationOrFormatting(t *testing.T) {
	literal := []byte("hostctl-secret-literal-that-must-not-leak")
	value := NewValue(literal)
	defer value.Destroy()
	outputs := []string{fmt.Sprint(value), fmt.Sprintf("%v", value), fmt.Sprintf("%#v", value)}
	//lint:ignore SA9005 the test asserts that marshalling a Value emits nothing
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	outputs = append(outputs, string(encoded))
	for _, output := range outputs {
		if strings.Contains(output, string(literal)) {
			t.Fatalf("secret appeared in output %q", output)
		}
	}
	value.Destroy()
	if len(value.Bytes()) != 0 {
		t.Fatal("destroy did not release the live buffer")
	}
	if !bytes.Equal(literal, []byte("hostctl-secret-literal-that-must-not-leak")) {
		t.Fatal("caller-owned input was unexpectedly modified")
	}
}
