package recovery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Git-on-my-level/hostctl/internal/schema"
	"github.com/Git-on-my-level/hostctl/internal/strictjson"
)

const (
	asksSchemaID    = "hostctl/review-exchange-asks/1.0"
	answersSchemaID = "hostctl/review-exchange-answers/1.0"
)

func readExample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "examples", "review-exchange", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// The worked example a stranger follows must be accepted by both the bundled
// schemas and the shipped reader.
func TestReviewExchangeExampleMatchesSchemasAndReader(t *testing.T) {
	v, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	asks := readExample(t, "asks.json")
	if findings := v.ValidateJSON(asksSchemaID, asks); len(findings) != 0 {
		t.Fatalf("asks example: %v", findings)
	}
	var doc ExchangeAsks
	if err := strictjson.Decode(asks, &doc); err != nil || doc.Schema != AsksSchema || len(doc.Asks) != 1 {
		t.Fatalf("asks example does not decode as hostctl writes it: %+v %v", doc, err)
	}
	answers := readExample(t, "answers.json")
	if findings := v.ValidateJSON(answersSchemaID, answers); len(findings) != 0 {
		t.Fatalf("answers example: %v", findings)
	}
	parsed, err := ParseExchangeAnswers(answers)
	if err != nil || parsed.Answers[0].AskID != doc.Asks[0].AskID {
		t.Fatalf("answers example refused or unbound: %+v %v", parsed, err)
	}
	if findings := v.ValidateJSON("hostctl/storage-config/2.0", readExample(t, "storage-class.json")); len(findings) != 0 {
		t.Fatalf("prescription example: %v", findings)
	}
}

// Every refusal the schema can express is a refusal of the reader too; the
// reader is never the weaker authority on decider-written answers.
func TestReviewExchangeAnswersSchemaAndReaderAgree(t *testing.T) {
	v, err := schema.NewValidator()
	if err != nil {
		t.Fatal(err)
	}
	valid := string(readExample(t, "answers.json"))
	for _, tc := range []struct {
		name, old, new string
		accept         bool
	}{
		{name: "example", accept: true},
		{name: "closed", old: `"outcome": "answered",
      "answer": "Reclaim",`, new: `"outcome": "closed",`, accept: true},
		{name: "unclear_text_is_still_an_answer", old: `"Reclaim"`, new: `"later"`, accept: true},
		{name: "wrong_schema", old: "hostctl-review-answers/1", new: "hostctl-review-answers/2"},
		{name: "foreign_ask", old: `"exchange:`, new: `"event:`},
		{name: "unknown_outcome", old: `"answered"`, new: `"pending"`},
		{name: "closed_with_answer", old: `"answered"`, new: `"closed"`},
		{name: "answered_without_answer", old: `"answer": "Reclaim",`, new: ``},
		{name: "blank_responder", old: `"operator"`, new: `" "`},
		{name: "offset_time", old: `15:30:00Z`, new: `15:30:00+01:00`},
		{name: "unknown_field", old: `"responder"`, new: `"note": "x", "responder"`},
		{name: "missing_answers", old: `"answers": [`, new: `"other": [`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := valid
			if tc.old != "" {
				if !strings.Contains(doc, tc.old) {
					t.Fatalf("mutation %q does not apply", tc.old)
				}
				doc = strings.Replace(doc, tc.old, tc.new, 1)
			}
			schemaOK := len(v.ValidateJSON(answersSchemaID, []byte(doc))) == 0
			_, readerErr := ParseExchangeAnswers([]byte(doc))
			if schemaOK != tc.accept || (readerErr == nil) != tc.accept {
				t.Fatalf("schema=%v reader=%v want=%v", schemaOK, readerErr, tc.accept)
			}
		})
	}
}
