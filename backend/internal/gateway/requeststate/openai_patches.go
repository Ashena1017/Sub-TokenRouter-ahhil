package requeststate

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// openai_patches.go groups small request edits by top-level member before
// constructing the final immutable body. Nested changes within one member keep
// their original order. Large untouched input and message fields are copied
// directly into one result allocation after the small replacements are ready.
//
// The fast path accepts ordinary object paths and bounded field metadata.
// Duplicate top-level keys, unusual path syntax, malformed input and large
// changed members select the existing sequential patch path. These cases have
// semantics that require the general rewriter. No-op results reuse the original
// slice, and every changed result has independent storage so shared ingress
// bytes remain available to retries and concurrent transport readers.

// openAIFieldEdit retains one original member and its replacement object.
type openAIFieldEdit struct {
	name string // decoded top-level member identity
	// raw borrows immutable source bytes during ApplyPatches. replacement owns the
	// changed member bytes, and patches retain caller values until encoding finishes.
	raw         []byte               // original serialized object member
	replacement []byte               // independently encoded replacement member
	patches     []openAIRequestPatch // ordered changes within this member
	changed     bool                 // encoded member differs from source
}

// applyGroupedPatches constructs one body for independent small-member edits.
// The boolean reports whether this path handled the input; false asks the
// caller to apply its general ordered patch implementation.
// Each group is rewritten as a small object so repeated nested operations keep
// their queue order. Untouched large fields are copied directly into the final
// allocation. Duplicate roots and unusual paths require the general rewriter's
// lookup rules; rejecting those inputs here prevents regrouping from changing
// which duplicate field or array element a patch selects.
func (view OpenAIRequestView) applyGroupedPatches() ([]byte, bool, error) {
	if len(view.patches) < 2 || !gjson.ValidBytes(view.body) {
		return nil, false, nil
	}
	root := wirejson.ParseView(view.body)
	if !root.IsObject() {
		return nil, false, nil
	}
	groups := make(map[string][]openAIRequestPatch)
	order := make([]string, 0, len(view.patches))
	for _, patch := range view.patches {
		if !ordinaryObjectPath(patch.path) {
			return nil, false, nil
		}
		name, _, _ := strings.Cut(patch.path, ".")
		if _, exists := groups[name]; !exists {
			order = append(order, name)
		}
		groups[name] = append(groups[name], patch)
	}
	fields := make([]openAIFieldEdit, 0, 16)
	seen := make(map[string]bool)
	supported := true
	root.ForEach(func(key, value gjson.Result) bool {
		if len(fields) >= 512 || seen[key.Str] {
			supported = false
			return false
		}
		seen[key.Str] = true
		start, end := key.Index, value.Index+len(value.Raw)
		if start < 0 || end <= start || end > len(view.body) {
			supported = false
			return false
		}
		patches := groups[key.Str]
		if len(patches) > 0 && end-start > 64*1024 {
			supported = false
			return false
		}
		fields = append(fields, openAIFieldEdit{name: key.Str, raw: view.body[start:end], patches: patches})
		return true
	})
	if !supported {
		return nil, false, nil
	}
	for _, name := range order {
		if !seen[name] {
			fields = append(fields, openAIFieldEdit{name: name, patches: groups[name]})
		}
	}
	changed := false
	capacity := 2
	for index := range fields {
		field := &fields[index]
		if len(field.patches) > 0 {
			original := make([]byte, 0, len(field.raw)+2)
			original = append(original, '{')
			original = append(original, field.raw...)
			original = append(original, '}')
			replacement := original
			for _, patch := range field.patches {
				var err error
				if patch.delete {
					replacement, err = sjson.DeleteBytes(replacement, patch.path)
				} else {
					replacement, err = sjson.SetBytes(replacement, patch.path, patch.value)
				}
				if err != nil {
					return nil, true, err
				}
			}
			field.changed = !bytes.Equal(replacement, original)
			changed = changed || field.changed
			if field.changed {
				field.replacement = replacement[1 : len(replacement)-1]
			}
		}
		if field.changed {
			capacity += len(field.replacement) + 1
		} else {
			capacity += len(field.raw) + 1
		}
	}
	if !changed {
		return view.body, true, nil
	}
	result := make([]byte, 0, capacity)
	result = append(result, '{')
	written := false
	for _, field := range fields {
		raw := field.raw
		if field.changed {
			raw = field.replacement
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		if written {
			result = append(result, ',')
		}
		result = append(result, raw...)
		written = true
	}
	result = append(result, '}')
	return result, true, nil
}

// ordinaryObjectPath restricts grouped edits to literal object member names.
// Numeric array indices, modifiers and escaped paths use the general rewriter,
// whose path grammar determines their original behavior.
func ordinaryObjectPath(path string) bool {
	for part := range strings.SplitSeq(path, ".") {
		if part == "" || part[0] >= '0' && part[0] <= '9' {
			return false
		}
		for _, character := range part {
			if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '_' {
				continue
			}
			return false
		}
	}
	return path != ""
}
