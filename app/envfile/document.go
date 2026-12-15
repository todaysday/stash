// Package envfile preserves dotenv source text while using the Compose value parser.
package envfile

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/compose-spec/compose-go/v2/dotenv"
)

var (
	keyPattern          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	assignment          = regexp.MustCompile(`^[\t ]*(?:export[\t ]+)?([A-Za-z_][A-Za-z0-9_]*)[\t ]*[=:][\t ]*`)
	commentedAssignment = regexp.MustCompile(`^[\t ]*(?:export[\t ]+)?([A-Za-z_][A-Za-z0-9_]*)[\t ]*=`)
	ErrSyntax           = errors.New("invalid or unsupported dotenv syntax")
	ErrVersion          = errors.New("file changed; reload before saving")
)

type record struct {
	key     string
	start   int
	end     int
	valueAt int
	tail    string
}

// Document keeps the original byte spans needed to edit one record.
type Document struct {
	data    []byte
	records []record
	Values  map[string]string
}

// Parse supports explicit Compose assignments, with literal values and comments.
// Inherited names, duplicate names and expansion from external environment are ambiguous.
func Parse(data []byte) (*Document, error) {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) != -1 {
		return nil, ErrSyntax
	}
	doc := &Document{data: data, Values: make(map[string]string)}
	for offset := 0; offset < len(data); {
		start := offset
		part, next := physicalLine(data, start)
		offset = next
		statement := strings.TrimSpace(strings.TrimPrefix(part, "\uFEFF"))
		if statement == "" || strings.HasPrefix(statement, "#") {
			continue
		}

		prefix := 0
		if start == 0 && strings.HasPrefix(part, "\uFEFF") {
			prefix = len("\uFEFF")
		}
		match := assignment.FindStringSubmatchIndex(part[prefix:])
		if match == nil {
			return nil, ErrSyntax
		}
		key := part[prefix+match[2] : prefix+match[3]]
		if _, duplicate := doc.Values[key]; duplicate {
			return nil, fmt.Errorf("duplicate dotenv key %s", key)
		}
		valueAt := start + prefix + match[1]
		token, tail, end, err := valueSpan(data, valueAt, offset)
		if err != nil {
			return nil, fmt.Errorf("%w for %s", err, key)
		}
		offset = end
		values, err := dotenv.Parse(strings.NewReader(key + "=" + token))
		if err != nil || len(values) != 1 {
			return nil, fmt.Errorf("%w for %s", ErrSyntax, key)
		}
		doc.Values[key] = values[key]
		doc.records = append(doc.records, record{key: key, start: start + prefix, end: end, valueAt: valueAt, tail: tail})
	}

	// Also verify the untouched whole file with the actual Compose parser.
	values, err := dotenv.Parse(bytes.NewReader(data))
	if err != nil || !maps.Equal(values, doc.Values) {
		return nil, ErrSyntax
	}
	return doc, nil
}

func physicalLine(data []byte, start int) (string, int) {
	end := bytes.IndexByte(data[start:], '\n')
	if end == -1 {
		return string(data[start:]), len(data)
	}
	return string(data[start : start+end+1]), start + end + 1
}

func valueSpan(data []byte, at, end int) (token, tail string, next int, err error) {
	value := string(data[at:end])
	if len(value) > 0 && (value[0] == '\'' || value[0] == '"') {
		quote := value[0]
		escaped := false
		for i := at + 1; i < len(data); i++ {
			if data[i] == quote && !escaped {
				token = string(data[at : i+1])
				tail, end = physicalLine(data, i+1)
				rest := strings.TrimSpace(tail)
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return "", "", 0, ErrSyntax
				}
				if quote == '"' && hasExpansion(token) {
					return "", "", 0, ErrSyntax
				}
				return token, tail, end, nil
			}
			escaped = data[i] == '\\' && !escaped
		}
		return "", "", 0, ErrSyntax
	}
	comment := strings.Index(value, " #")
	if comment < 0 {
		comment = len(value)
	}
	token = strings.TrimRight(value[:comment], " \t\r\n")
	if hasExpansion(token) {
		return "", "", 0, ErrSyntax
	}
	return token, value[len(token):], end, nil
}

func hasExpansion(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] == '\\' || s[i] == '$') && i+1 < len(s) && s[i+1] == '$' {
			i++
			continue
		}
		if s[i] == '$' && i+1 < len(s) && (s[i+1] == '{' || s[i+1] == '_' ||
			s[i+1] >= 'a' && s[i+1] <= 'z' || s[i+1] >= 'A' && s[i+1] <= 'Z') {
			return true
		}
	}
	return false
}

// Edit replaces or removes one assignment, or adds a missing one.
func (d *Document) Edit(key, value string, remove bool) ([]byte, error) {
	if !keyPattern.MatchString(key) || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return nil, ErrSyntax
	}
	encoded := strings.ReplaceAll(strconv.Quote(value), "$", "$$")
	var edited []byte
	found := false
	for _, r := range d.records {
		if r.key != key {
			continue
		}
		found = true
		if remove {
			remainder := ""
			if strings.HasPrefix(strings.TrimSpace(r.tail), "#") {
				remainder = strings.TrimLeft(r.tail, " \t")
			}
			edited = bytes.Join([][]byte{d.data[:r.start], []byte(remainder), d.data[r.end:]}, nil)
		} else if d.Values[key] != value {
			edited = bytes.Join([][]byte{d.data[:r.valueAt], []byte(encoded + r.tail), d.data[r.end:]}, nil)
		}
		break
	}
	if !found && !remove {
		eol := "\n"
		if bytes.Contains(d.data, []byte("\r\n")) {
			eol = "\r\n"
		}
		sep := ""
		if len(d.data) != 0 && d.data[len(d.data)-1] != '\n' {
			sep = eol
		}
		edited = bytes.Join([][]byte{d.data, []byte(sep + key + "=" + encoded + eol)}, nil)
	}
	if edited == nil {
		return d.data, nil
	}
	next, err := Parse(edited)
	if err != nil {
		return nil, err
	}
	expected := maps.Clone(d.Values)
	if remove {
		delete(expected, key)
	} else {
		expected[key] = value
	}
	if !maps.Equal(expected, next.Values) {
		return nil, ErrSyntax
	}
	return edited, nil
}

// ExampleFields extracts variable names and preceding comments from an optional example.
// Only descriptions are retained. Example values are never imported into an env file.
func ExampleFields(path string) map[string]string {
	fields := map[string]string{}
	if path == "" {
		return fields
	}
	f, err := os.Open(path)
	if err != nil {
		return fields
	}
	defer f.Close()
	scanner := bufio.NewScanner(io.LimitReader(f, maxFile))
	var comments []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			comments = nil
			continue
		}
		comment := strings.HasPrefix(line, "#")
		if comment {
			line = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		}
		matcher := assignment
		if comment {
			// Colon is supported for active dotenv entries, but prose such as
			// "Optional: use the default" is not a commented variable example.
			matcher = commentedAssignment
		}
		if match := matcher.FindStringSubmatch(line); len(match) > 0 {
			fields[match[1]] = strings.Join(comments, " ")
			comments = nil
		} else if comment {
			comments = append(comments, line)
		} else {
			comments = nil
		}
	}
	return fields
}
