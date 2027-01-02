package logmask

import (
	"strings"
	"testing"
)

func TestRegexpMasker(t *testing.T) {
	tests := []struct {
		name         string
		in, expected string
	}{
		// a URL query and a form body
		{
			"url in an error text",
			`Get "http://example.com/pay?order=1&access_token=0123456789abcdef&sign=fedcba9876543210": dial tcp: connection refused`,
			`Get "http://example.com/pay?order=1&access_token=0123` + sensitivePlaceholder + `&sign=fedc` + sensitivePlaceholder + `": dial tcp: connection refused`,
		},
		{
			"first parameter of a url",
			`http://example.com/pay?access_token=0123456789abcdef`,
			`http://example.com/pay?access_token=0123` + sensitivePlaceholder,
		},
		{
			"form body",
			`access_token=0123456789abcdef&status=error&pin=1111`,
			`access_token=0123` + sensitivePlaceholder + `&status=error&pin=` + sensitivePlaceholder,
		},
		{
			"pair inside other text",
			`<html><body>invalid access_token=0123456789abcdef</body></html>`,
			`<html><body>invalid access_token=0123` + sensitivePlaceholder + `</body></html>`,
		},
		{
			"value with commas",
			`pin=1111,2222,3333&status=error`,
			`pin=111` + sensitivePlaceholder + `&status=error`,
		},

		// JSON-like text
		{
			"json string",
			`{"status":"error","access_token":"0123456789abcdef"}`,
			`{"status":"error","access_token":"0123` + sensitivePlaceholder + `"}`,
		},
		{
			"json with spaces and a number",
			`{"status": "error", "pin" : 1111, "access_token" : "0123456789abcdef"}`,
			`{"status": "error", "pin" : "` + sensitivePlaceholder + `", "access_token" : "0123` + sensitivePlaceholder + `"}`,
		},
		{
			"json cut short inside the value",
			`{"status":"error","access_token":"0123456789abc`,
			`{"status":"error","access_token":"012` + sensitivePlaceholder,
		},
		{
			"json cut short after the value",
			`{"status":"error","access_token":"0123456789abcdef"`,
			`{"status":"error","access_token":"0123` + sensitivePlaceholder + `"`,
		},
		{
			"json string with an escaped quote",
			`{"access_token":"0123\"456789abcdef","status":"error"}`,
			`{"access_token":"0123` + sensitivePlaceholder + `","status":"error"}`,
		},
		{
			"json string ending with a backslash",
			`{"access_token":"0123456789abcde\\","status":"error"}`,
			`{"access_token":"0123` + sensitivePlaceholder + `","status":"error"}`,
		},
		{
			"json object and array values",
			`{"access_token":{"type":"x","value":"0123456789abcdef"},"pin":[1111,"}"],"status":"error"}`,
			`{"access_token":"` + sensitivePlaceholder + `","pin":"` + sensitivePlaceholder + `","status":"error"}`,
		},
		{
			"json object cut short",
			`{"status":"error","access_token":{"value":"0123456789abcdef"`,
			`{"status":"error","access_token":"` + sensitivePlaceholder + `"`,
		},
		{
			"json escaped inside a string",
			`{"raw":"{\"access_token\":\"0123456789abcdef\",\"pin\":1111}"`,
			`{"raw":"{\"access_token\":\"0123` + sensitivePlaceholder + `\",\"pin\":` + sensitivePlaceholder + `}"`,
		},
		{
			"key without a value",
			`{"access_token":`,
			`{"access_token":`,
		},

		// XML-like text
		{
			"xml elements",
			`<response><access_token>0123456789abcdef</access_token><pin type="x">1111</pin></response>`,
			`<response><access_token>0123` + sensitivePlaceholder + `</access_token><pin type="x">` + sensitivePlaceholder + `</pin></response>`,
		},
		{
			"xml element with nested elements",
			`<access_token><value>0123456789abcdef</value></access_token><status>error</status>`,
			`<access_token><value` + sensitivePlaceholder + `</access_token><status>error</status>`,
		},
		{
			"xml element cut short",
			`<response><access_token>0123456789abc`,
			`<response><access_token>012` + sensitivePlaceholder,
		},
		{
			"xml element without a closing tag",
			`<access_token><value>0123456789abcdef</value><status>error</status>`,
			`<access_token><value` + sensitivePlaceholder,
		},
		{
			"empty xml element",
			`<access_token/><status>error</status>`,
			`<access_token/><status>error</status>`,
		},
		{
			"xml attributes",
			`<auth access_token="0123456789abcdef" pin='1111' status="error"/>`,
			`<auth access_token="0123` + sensitivePlaceholder + `" pin='` + sensitivePlaceholder + `' status="error"/>`,
		},

		// syntaxes mixed up
		{
			"a value of one syntax inside a value of another",
			`{"pin":"<auth pin="0123456789abcdef"/>`,
			`{"pin":"<a` + sensitivePlaceholder + `"0123` + sensitivePlaceholder + `"/>`,
		},
		{
			"values found inside one another are masked as one",
			`<access_token>{"access_token":"0123456789abcdef"}</access_token>`,
			`<access_token>{"acce` + sensitivePlaceholder + `</access_token>`,
		},

		// what must stay
		{
			"similar names",
			`token_type=bearer&my_access_token=1&access_token_id=2&{"access_token_type":"x"}`,
			`token_type=bearer&my_access_token=1&access_token_id=2&{"access_token_type":"x"}`,
		},
		{
			"nothing to mask",
			`<html><body>502 Bad Gateway</body></html>`,
			`<html><body>502 Bad Gateway</body></html>`,
		},
		{
			"empty text",
			``,
			``,
		},
	}

	masker := NewRegexpMasker([]string{"access_token", "sign", "pin"})

	for _, tt := range tests {
		if got := masker.MaskText(tt.in); got != tt.expected {
			t.Errorf("%s:\n     got: %s\nexpected: %s", tt.name, got, tt.expected)
		}
	}
}

func TestRegexpMaskerNames(t *testing.T) {
	// a name is matched literally, whatever characters it has
	masker := NewRegexpMasker([]string{"user.pin", "a+b", ""})

	in := `user.pin=1111&userxpin=2222&a+b=3333&aab=4444`
	expected := `user.pin=` + sensitivePlaceholder + `&userxpin=2222&a+b=` + sensitivePlaceholder + `&aab=4444`

	if got := masker.MaskText(in); got != expected {
		t.Errorf("got: %s, expected: %s", got, expected)
	}

	// a name given twice masks once
	if got := NewRegexpMasker([]string{"pin", "pin"}).MaskText("pin=0123456789abcdef"); got != "pin=0123"+sensitivePlaceholder {
		t.Errorf("repeated name: got: %s", got)
	}

	// the zero value masks nothing
	if got := (RegexpMasker{}).MaskText(in); got != in {
		t.Errorf("zero value: got: %s, expected: %s", got, in)
	}
}

// FuzzRegexpMasker plants a value into every supported syntax: whatever the
// value and the text around it, the value must not survive the masking.
func FuzzRegexpMasker(f *testing.F) {
	f.Add("0123456789abcdef", "status=error", "tail")
	f.Add("s3cr3t-value-with-dashes", `{"a":1}`, "")
	f.Add("ABCDEFGH", "", `<b>x</b>`)
	f.Add("percent%20encoded%2Fvalue", "x", "y")
	f.Add("0123456789abcdef", `"secret":{`, `<secret>`)
	// found by the fuzzer: a value holding the name another value is recognized by
	f.Add("00000000", `"secret":"`, "0")
	f.Add("00000000", `secret="`, "0")

	masker := NewRegexpMasker([]string{"secret"})

	// the text put right before and right after the value
	syntaxes := []struct{ left, right string }{
		{`?a=1&secret=`, `&b=2 `},
		{` secret=`, ` `},
		{`{"a":1,"secret":"`, `","b":2}`},
		{`{"a":1, "secret" : "`, `"`},
		{`{\"secret\":\"`, `\"}`},
		{`<r><secret>`, `</secret></r>`},
		{`<r secret="`, `"/>`},
		{`<r secret='`, `'/>`},
	}

	f.Fuzz(func(t *testing.T, value, before, after string) {
		// the value has to be a plain token: long enough not to be found in
		// the placeholder or in the text around by chance, and free of the
		// characters that delimit a value in the syntaxes above
		if len(value) < 8 || strings.ContainsAny(value, " \t\r\n\f\"'\\<>&;=?)}]{[(,*") {
			t.Skip()
		}

		if strings.Contains(before, value) || strings.Contains(after, value) {
			t.Skip()
		}

		for _, syntax := range syntaxes {
			// the same text cut short right after the value
			for _, text := range []string{
				before + syntax.left + value + syntax.right + after,
				before + syntax.left + value,
			} {
				if got := masker.MaskText(text); strings.Contains(got, value) {
					t.Errorf("the value survived\n   text: %q\n    got: %q", text, got)
				}
			}
		}
	})
}
