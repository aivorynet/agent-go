package capture

import (
	"encoding/json"
	"regexp"
)

const hidden = "[hidden]"

var secretName = regexp.MustCompile(`(?i)pass(word|wd|phrase)?$|pwd|secret|token|api_?key|access_?key|private_?key|credential|authorization|cookie|session_?id|dsn$|connection_?string`)

var secretText = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^\s:/@]*:)[^\s@/]+(@)`), "${1}" + hidden + "${2}"},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "${1} " + hidden},
	{regexp.MustCompile(`(?i)\b((?:password|passwd|pwd|secret|token|api_?key)["']?\s*[=:]\s*["']?)[^\s"'&,;}]+`), "${1}" + hidden},
	{regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`), hidden},
	{regexp.MustCompile(`\b(?:sk|pk|rk|ghp|gho|ghs|glpat|xox[abpr]|aiv_mon|AKIA)[-_]?[A-Za-z0-9_-]{12,}`), hidden},
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`), hidden},
}

func scrubText(s string) string {
	for _, t := range secretText {
		s = t.pattern.ReplaceAllString(s, t.replacement)
	}
	return s
}

// Scrub removes secrets before the capture leaves the process.
func Scrub(c *ExceptionCapture) {
	c.Message = scrubText(c.Message)
	for name, v := range c.LocalVariables {
		c.LocalVariables[name] = scrubVariable(v)
	}
	for key, value := range c.Context {
		c.Context[key] = scrubNamed(key, value)
	}
}

func scrubVariable(v Variable) Variable {
	if secretName.MatchString(v.Name) {
		return Variable{Name: v.Name, Type: v.Type, Value: hidden}
	}
	v.Value = scrubText(v.Value)
	for name, child := range v.Children {
		v.Children[name] = scrubVariable(child)
	}
	for i, element := range v.ArrayElements {
		v.ArrayElements[i] = scrubVariable(element)
	}
	return v
}

func scrubNamed(name string, value interface{}) interface{} {
	if value == nil {
		return nil
	}
	if secretName.MatchString(name) {
		return hidden
	}
	return scrubValue(value)
}

// scrubValue returns a copy. The value of the program must not change.
func scrubValue(value interface{}) interface{} {
	switch v := value.(type) {
	case string:
		return scrubText(v)
	case bool, int, int64, float64:
		return v
	case error:
		return scrubText(v.Error())
	case map[string]interface{}:
		out := make(map[string]interface{}, len(v))
		for key, item := range v {
			out[key] = scrubNamed(key, item)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(v))
		for i, item := range v {
			out[i] = scrubValue(item)
		}
		return out
	}
	// Any other type: look at it as JSON. A value that JSON cannot show would lose the whole report.
	raw, err := json.Marshal(value)
	if err != nil {
		return "[not shown]"
	}
	var generic interface{}
	if json.Unmarshal(raw, &generic) != nil {
		return "[not shown]"
	}
	return scrubValue(generic)
}
