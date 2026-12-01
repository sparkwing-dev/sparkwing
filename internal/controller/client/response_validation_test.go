package client

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sparkwing-dev/sparkwing/sparkwing/protocol/apierr"
)

type validationLeaf struct {
	Name  string          `json:"name"`
	Count int             `json:"count"`
	Note  string          `json:"note,omitempty"`
	Raw   json.RawMessage `json:"raw"`
	At    time.Time       `json:"at"`
}

type validationEmbedded struct {
	Shared string `json:"shared"`
}

type validationRoot struct {
	validationEmbedded
	ID      string                    `json:"id"`
	Leaf    validationLeaf            `json:"leaf"`
	Ptr     *validationLeaf           `json:"ptr"`
	List    []validationLeaf          `json:"list"`
	ByName  map[string]validationLeaf `json:"by_name"`
	Bytes   []byte                    `json:"bytes"`
	Failure *apierr.Error             `json:"failure"`
	Deep    [][]*validationLeaf       `json:"deep"`
}

func validationLeafJSON(name string) string {
	return `{"name":"` + name + `","count":1,"raw":{"x":[1]},"at":"2026-01-01T00:00:00Z"}`
}

func validationRootJSON() string {
	return `{"shared":"s","id":"r","leaf":` + validationLeafJSON("leaf") +
		`,"ptr":` + validationLeafJSON("ptr") +
		`,"list":[` + validationLeafJSON("list") + `]` +
		`,"by_name":{"a":` + validationLeafJSON("map") + `}` +
		`,"bytes":"AQI=","failure":{"code":"x","message":"y"}` +
		`,"deep":[[` + validationLeafJSON("deep") + `]]}`
}

func TestResponseValidationAcceptsAndRefusesAtEveryLevel(t *testing.T) {
	leaf := func(name string) string { return validationLeafJSON(name) }
	for _, tc := range []struct {
		name, from, to, want string
	}{
		{"valid", "", "", ""},
		{"top extra field", `"id":"r",`, `"id":"r","future":{"a":[true]},`, ""},
		{"top escaped canonical name", `"id":"r"`, `"\u0069d":"r"`, ""},
		{"top missing field", `"id":"r",`, ``, "controller response is missing id"},
		{"embedded missing field", `"shared":"s",`, ``, "controller response is missing shared"},
		{"top wrong case beside canonical", `"id":"r",`, `"id":"r","ID":"r",`, "controller response has a noncanonical field name"},
		{"top wrong case only", `"id":"r"`, `"ID":"r"`, "controller response has a noncanonical field name"},
		{"top unicode fold", `"shared":"s"`, `"shared":"s","ſhared":"s"`, "controller response has a noncanonical field name"},
		{"top escaped unicode fold", `"shared":"s"`, `"shared":"s","\u017fhared":"s"`, "controller response has a noncanonical field name"},
		{"top duplicate", `"id":"r"`, `"id":"r","id":"r"`, "controller HTTP 200 OK: duplicate controller response field"},
		{"top escaped duplicate", `"id":"r"`, `"id":"r","i\u0064":"r"`, "duplicate controller response field"},
		{"top unknown duplicate", `"id":"r"`, `"id":"r","x":1,"x":1`, "duplicate controller response field"},
		{"top invalid UTF-8 duplicate", `"id":"r"`, "\"id\":\"r\",\"\xff\":1,\"\xfe\":1", "duplicate controller response field"},
		{"top error field", `"id":"r"`, `"id":"r","error":{"code":"x","message":"y"}`, "successful controller response contains an error"},
		{"top null struct", `"leaf":` + leaf("leaf"), `"leaf":null`, "controller response field leaf: null is not a struct"},
		{"top null string", `"id":"r"`, `"id":null`, "controller response field id: null is not a string"},
		{"top null pointer", `"ptr":` + leaf("ptr"), `"ptr":null`, ""},
		{"top null slice", `"list":[` + leaf("list") + `]`, `"list":null`, ""},
		{"top null map", `"by_name":{"a":` + leaf("map") + `}`, `"by_name":null`, ""},
		{"top wrong scalar type", `"id":"r"`, `"id":5`, "decode controller response"},
		{"top not object", validationRootJSON(), `[]`, "controller response must be a JSON object"},
		{"top trailing value", validationRootJSON(), validationRootJSON() + ` {}`, "malformed controller response"},
		{"nested syntax error", `"count":1,"raw":{"x":[1]},"at":"2026-01-01T00:00:00Z"}]]`, `"count":1,"raw":{"x":[1,]},"at":"2026-01-01T00:00:00Z"}]]`, "controller HTTP 200 OK: malformed controller response"},
		{"struct missing field", `{"name":"leaf",`, `{`, "controller response field leaf: controller response is missing name"},
		{"struct missing optional field", `"name":"leaf","count":1`, `"name":"leaf","count":1,"note":"x"`, ""},
		{"struct wrong case", `{"name":"leaf"`, `{"Name":"leaf"`, "controller response field leaf: controller response has a noncanonical field name"},
		{"struct wrong case optional", `{"name":"leaf"`, `{"name":"leaf","NOTE":"x"`, "controller response field leaf: controller response has a noncanonical field name"},
		{"struct duplicate", `{"name":"leaf"`, `{"name":"leaf","name":"leaf"`, "controller response field leaf: duplicate controller response field"},
		{"struct not object", `"leaf":` + leaf("leaf"), `"leaf":[]`, "controller response field leaf: controller response must be a JSON object"},
		{"struct string value", `"leaf":` + leaf("leaf"), `"leaf":"x"`, "controller response field leaf: controller response must be a JSON object"},
		{"struct wrong scalar type", `"name":"leaf","count":1`, `"name":"leaf","count":"x"`, "decode controller response"},
		{"struct null unmarshaler", `"name":"leaf","count":1,"raw":{"x":[1]},"at":"2026-01-01T00:00:00Z"`, `"name":"leaf","count":1,"raw":{"x":[1]},"at":null`, "controller response field leaf: controller response field at: null is not a struct"},
		{"raw message keeps duplicates", `"name":"leaf","count":1,"raw":{"x":[1]}`, `"name":"leaf","count":1,"raw":{"x":1,"x":2}`, ""},
		{"raw message null", `"name":"leaf","count":1,"raw":{"x":[1]}`, `"name":"leaf","count":1,"raw":null`, ""},
		{"untyped extra field keeps duplicates", `{"name":"leaf"`, `{"name":"leaf","future":{"a":1,"a":2}`, ""},
		{"pointer missing field", `{"name":"ptr",`, `{`, "controller response field ptr: controller response is missing name"},
		{"pointer wrong case", `{"name":"ptr"`, `{"NAME":"ptr"`, "controller response field ptr: controller response has a noncanonical field name"},
		{"slice element missing field", `{"name":"list",`, `{`, "controller response field list: controller response is missing name"},
		{"slice element duplicate", `{"name":"list"`, `{"name":"list","name":"list"`, "controller response field list: duplicate controller response field"},
		{"slice element null", `"list":[` + leaf("list") + `]`, `"list":[null]`, "controller response field list: null is not a struct"},
		{"slice not array", `"list":[` + leaf("list") + `]`, `"list":` + leaf("list"), "controller response field list: expected an array"},
		{"map value missing field", `{"name":"map",`, `{`, "controller response field by_name: controller response is missing name"},
		{"map value wrong case", `{"name":"map"`, `{"nAme":"map"`, "controller response field by_name: controller response has a noncanonical field name"},
		{"map duplicate key", `"by_name":{"a":` + leaf("map") + `}`, `"by_name":{"a":` + leaf("map") + `,"a":` + leaf("map") + `}`, "controller response field by_name: duplicate controller response field"},
		{"map escaped duplicate key", `"by_name":{"a":` + leaf("map") + `}`, `"by_name":{"a":` + leaf("map") + `,"\u0061":` + leaf("map") + `}`, "controller response field by_name: duplicate controller response field"},
		{"map not object", `"by_name":{"a":` + leaf("map") + `}`, `"by_name":[]`, "controller response field by_name: controller response must be a JSON object"},
		{"map value null", `"by_name":{"a":` + leaf("map") + `}`, `"by_name":{"a":null}`, "controller response field by_name: null is not a struct"},
		{"nested slice element missing field", `{"name":"deep",`, `{`, "controller response field deep: controller response is missing name"},
		{"nested slice element wrong case", `{"name":"deep"`, `{"name":"deep","Count":1`, "controller response field deep: controller response has a noncanonical field name"},
		{"nested slice element null pointer", `"deep":[[` + leaf("deep") + `]]`, `"deep":[[null]]`, ""},
		{"nested slice inner not array", `"deep":[[` + leaf("deep") + `]]`, `"deep":[` + leaf("deep") + `]`, "controller response field deep: expected an array"},
		{"byte slice skips array check", `"bytes":"AQI="`, `"bytes":"AQIDBA=="`, ""},
		{"inner error null", `"failure":{"code":"x","message":"y"}`, `"failure":null`, "controller response field failure: error must be an object"},
		{"inner error incomplete", `"failure":{"code":"x","message":"y"}`, `"failure":{"code":"x"}`, "controller response field failure: error requires string code and message"},
		{"inner error not object", `"failure":{"code":"x","message":"y"}`, `"failure":"x"`, "controller response field failure: error must be an object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := validationRootJSON()
			if tc.from != "" || tc.to != "" {
				body = strings.Replace(body, tc.from, tc.to, 1)
				if body == validationRootJSON() {
					t.Fatal("mutation did not change fixture")
				}
			}
			var result validationRoot
			response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
			_, err := (&engineClient{}).readResponse(response, &result)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused valid response: %v", err)
			case tc.want != "" && err == nil:
				t.Fatalf("accepted response, want %q", tc.want)
			case tc.want != "" && !strings.Contains(err.Error(), tc.want):
				t.Fatalf("error %q, want %q", err, tc.want)
			}
		})
	}
}

func TestResponseValidationBoundsNestingDepth(t *testing.T) {
	for _, tc := range []struct {
		depth int
		ok    bool
	}{{10000, true}, {10001, false}} {
		inner := strings.Repeat("[", tc.depth-1) + strings.Repeat("]", tc.depth-1)
		body := `{"raw":` + inner + `}`
		var result struct {
			Raw json.RawMessage `json:"raw"`
		}
		response := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
		_, err := (&engineClient{}).readResponse(response, &result)
		if (err == nil) != tc.ok {
			t.Fatalf("depth %d: %v", tc.depth, err)
		}
	}
}
