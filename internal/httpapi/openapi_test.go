package httpapi

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
)

// These checks exercise the subset of JSON Schema used by our response contracts.
// They do not claim to replace a general OpenAPI conformance validator.
func contract(t *testing.T) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(openAPI, &d); err != nil {
		t.Fatal(err)
	}
	return d
}
func resolve(t *testing.T, d map[string]any, ref string) map[string]any {
	t.Helper()
	if !strings.HasPrefix(ref, "#/") {
		t.Fatalf("nonlocal reference %s", ref)
	}
	var v any = d
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("invalid reference %s", ref)
		}
		v = m[part]
	}
	s, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("unresolved reference %s", ref)
	}
	return s
}
func TestOpenAPIReferences(t *testing.T) {
	d := contract(t)
	var visit func(any)
	visit = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				resolve(t, d, ref)
			}
			for _, child := range x {
				visit(child)
			}
		case []any:
			for _, child := range x {
				visit(child)
			}
		}
	}
	visit(d)
}
func assertDocumentedResponse(t *testing.T, method, path string, w *httptest.ResponseRecorder) {
	t.Helper()
	d := contract(t)
	path = strings.Split(path, "?")[0]
	for pattern, item := range d["paths"].(map[string]any) {
		a, b := strings.Split(pattern, "/"), strings.Split(path, "/")
		if len(a) != len(b) {
			continue
		}
		match := true
		for i := range a {
			if a[i] != b[i] && !strings.HasPrefix(a[i], "{") {
				match = false
			}
		}
		if !match {
			continue
		}
		op, ok := item.(map[string]any)[strings.ToLower(method)].(map[string]any)
		if !ok {
			continue
		}
		response, ok := op["responses"].(map[string]any)[fmt.Sprint(w.Code)].(map[string]any)
		if !ok {
			t.Fatalf("undocumented status %s %s: %d", method, path, w.Code)
		}
		content, ok := response["content"].(map[string]any)
		if !ok {
			return
		}
		media, ok := content["application/json"].(map[string]any)
		if !ok {
			return
		}
		var v any
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		checkSchema(t, d, media["schema"].(map[string]any), v, path)
		return
	}
	t.Fatalf("undocumented route %s %s", method, path)
}
func checkSchema(t *testing.T, d, s map[string]any, v any, path string) {
	t.Helper()
	if ref, ok := s["$ref"].(string); ok {
		s = resolve(t, d, ref)
	}
	typ := "null"
	switch x := v.(type) {
	case map[string]any:
		typ = "object"
	case []any:
		typ = "array"
	case string:
		typ = "string"
	case bool:
		typ = "boolean"
	case float64:
		typ = "number"
		if math.Trunc(x) == x {
			typ = "integer"
		}
	}
	accepts := func(want string) bool { return want == typ || (want == "number" && typ == "integer") }
	switch want := s["type"].(type) {
	case string:
		if !accepts(want) {
			t.Fatalf("%s: expected %s got %s", path, want, typ)
		}
	case []any:
		ok := false
		for _, w := range want {
			ok = ok || accepts(w.(string))
		}
		if !ok {
			t.Fatalf("%s: unexpected %s", path, typ)
		}
	}
	if choices, ok := s["enum"].([]any); ok {
		found := false
		for _, c := range choices {
			found = found || fmt.Sprint(c) == fmt.Sprint(v)
		}
		if !found {
			t.Fatalf("%s: invalid enum %v", path, v)
		}
	}
	switch x := v.(type) {
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		if req, ok := s["required"].([]any); ok {
			for _, k := range req {
				if _, exists := x[k.(string)]; !exists {
					t.Fatalf("%s: missing %s", path, k)
				}
			}
		}
		for k, value := range x {
			if sub, ok := props[k].(map[string]any); ok {
				checkSchema(t, d, sub, value, path+"."+k)
			} else if s["additionalProperties"] == false {
				t.Fatalf("%s: unexpected field %s", path, k)
			}
		}
	case []any:
		if sub, ok := s["items"].(map[string]any); ok {
			for _, value := range x {
				checkSchema(t, d, sub, value, path+"[]")
			}
		}
	}
}
