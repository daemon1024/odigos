package destination

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	odigosdest "github.com/odigos-io/odigos/destinations"
)

// RedactedValue stands in for a credential on every destination the GraphQL API returns. Header values
// and catalog `secret` fields are write-only: the API says that a value is set, never what it is.
//
// The same string is accepted back on create and update as "keep the stored value", so a client can send a
// destination it read without first deleting every credential it holds. A real credential that happens to
// equal this string cannot be stored, which no vendor key does.
const RedactedValue = "••••••••"

type headerEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// redactedHeaderKeys are the config keys holding OTLP headers. They are not `secret` in the catalog,
// because a header list is mostly names, but the values are the destination's credential in practice
// (`api-key`, `Authorization: Bearer …`).
var redactedHeaderKeys = []string{configOTLPGRPCHeaders, configOTLPHTTPHeaders}

// RedactConfig returns a copy of cfg that is safe to return to any API caller: every OTLP header keeps its
// name with RedactedValue as its value, and every non-empty catalog `secret` field of destType becomes
// RedactedValue.
func RedactConfig(destType string, cfg map[string]any) map[string]any {
	out := copyStringAnyMap(cfg)
	if out == nil {
		return nil
	}
	for _, key := range redactedHeaderKeys {
		raw, ok := out[key]
		if !ok || isEmptyValue(raw) {
			continue
		}
		out[key] = redactHeaders(raw)
	}
	for name := range secretFieldNames(destType) {
		if v, ok := out[name]; ok && !isEmptyValue(v) {
			out[name] = RedactedValue
		}
	}
	return out
}

// RestoreRedactedConfig puts the stored value back wherever in carries RedactedValue: a `secret` field by
// its name, a header by its key. stored is nil on create.
//
// It fails when a redacted value has nothing to restore — a header renamed or added with the mask still as
// its value, or a create — because storing the mask as a credential would only surface later as an export
// the vendor rejects.
//
// When the restored header list equals the stored one, the stored string is kept as it was, so a save that
// changes nothing writes the same config and nothing downstream sees a change.
func RestoreRedactedConfig(destType string, in, stored map[string]any) (map[string]any, error) {
	out := copyStringAnyMap(in)
	if out == nil {
		return nil, nil
	}
	for name := range secretFieldNames(destType) {
		if !isRedacted(out[name]) {
			continue
		}
		prev, ok := stored[name]
		if !ok || isEmptyValue(prev) {
			return nil, fmt.Errorf("field %s has no stored value to keep; enter its value", name)
		}
		out[name] = prev
	}
	for _, key := range redactedHeaderKeys {
		raw, ok := out[key].(string)
		if !ok || !strings.Contains(raw, RedactedValue) {
			continue
		}
		restored, err := restoreHeaders(raw, stored[key])
		if err != nil {
			return nil, err
		}
		out[key] = restored
	}
	return out, nil
}

// redactHeaders masks the values of a header list. A list that does not parse is masked whole: it cannot
// be shown safely, and nothing a client sends back will match the mask, so it is never silently kept.
func redactHeaders(raw any) any {
	s, ok := raw.(string)
	if !ok {
		return RedactedValue
	}
	list, ok := decodeHeaders(s)
	if !ok {
		return RedactedValue
	}
	for i := range list {
		list[i].Value = RedactedValue
	}
	return encodeHeaders(list)
}

func restoreHeaders(raw string, stored any) (any, error) {
	// The whole list came back as the mask: it was a list redactHeaders could not parse, kept as stored.
	if raw == RedactedValue {
		if isEmptyValue(stored) {
			return nil, fmt.Errorf("headers have no stored value to keep; enter them again")
		}
		return stored, nil
	}
	list, ok := decodeHeaders(raw)
	if !ok {
		return "", fmt.Errorf("headers are not a list of {key, value} entries")
	}
	storedRaw, _ := stored.(string)
	storedList, _ := decodeHeaders(storedRaw)
	// The last entry for a key wins, as it does where the headers are applied (parseOTLPHeaders).
	storedValues := make(map[string]string, len(storedList))
	for _, h := range storedList {
		storedValues[h.Key] = h.Value
	}
	for i, h := range list {
		if h.Value != RedactedValue {
			continue
		}
		prev, ok := storedValues[h.Key]
		if !ok || prev == "" {
			return "", fmt.Errorf("header %q has no stored value to keep; enter its value", h.Key)
		}
		list[i].Value = prev
	}
	if headersEqual(list, storedList) {
		return storedRaw, nil
	}
	return encodeHeaders(list), nil
}

func decodeHeaders(raw string) ([]headerEntry, bool) {
	if strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var list []headerEntry
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, false
	}
	return list, true
}

// encodeHeaders writes the list in the form the UI writes it. HTML escaping is off so a key such as
// `x-a&b` survives a round trip unchanged.
func encodeHeaders(list []headerEntry) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(list); err != nil {
		return RedactedValue
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func headersEqual(a, b []headerEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// secretFieldNames is the set of fields the Odigos catalog marks `secret` for destType. A type the catalog
// does not know (the managed-Collector route marker) has none.
func secretFieldNames(destType string) map[string]bool {
	if err := odigosdest.Load(); err != nil {
		return nil
	}
	entry, ok := odigosdest.GetDestinationByType(strings.ToLower(strings.TrimSpace(destType)))
	if !ok {
		return nil
	}
	out := make(map[string]bool)
	for _, f := range entry.Spec.Fields {
		if f.Secret {
			out[f.Name] = true
		}
	}
	return out
}

func isRedacted(v any) bool {
	s, ok := v.(string)
	return ok && s == RedactedValue
}

func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	return ok && s == ""
}
