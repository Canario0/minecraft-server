package instance

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Property returns a setting from server.properties, or "" if it is not there.
// Without a level-name Minecraft uses "world", and so does this.
func Property(dir, key string) (string, error) {
	path := filepath.Join(dir, "server.properties")
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", unreadable(path, err)
	}
	props, err := parseProperties(data)
	if err != nil {
		return "", unreadable(path, err)
	}
	v, ok := props[key]
	if !ok && key == "level-name" {
		return "world", nil
	}
	return v, nil
}

// parseProperties reads the format of java.util.Properties. The last value of a
// repeated key wins.
func parseProperties(data []byte) (map[string]string, error) {
	var text []rune
	if utf8.Valid(data) {
		text = []rune(string(data))
	} else { // Minecraft falls back to Latin-1
		for _, b := range data {
			text = append(text, rune(b))
		}
	}
	props := map[string]string{}
	for _, line := range logicalLines(text) {
		end, escaped := 0, false
		for end < len(line) && (escaped || !strings.ContainsRune(" \t\f=:", line[end])) {
			escaped = line[end] == '\\' && !escaped
			end++
		}
		rest := trimBlank(line[end:])
		if len(rest) > 0 && (rest[0] == '=' || rest[0] == ':') {
			rest = trimBlank(rest[1:])
		}
		key, err := unescape(line[:end])
		if err != nil {
			return nil, err
		}
		if props[key], err = unescape(rest); err != nil {
			return nil, err
		}
	}
	return props, nil
}

// logicalLines drops comments and blank lines and joins the lines that end in
// an odd number of backslashes with the next one.
func logicalLines(text []rune) [][]rune {
	var lines [][]rune
	var cur []rune
	joining := false
	for len(text) > 0 {
		end := 0
		for end < len(text) && text[end] != '\n' && text[end] != '\r' {
			end++
		}
		line := trimBlank(text[:end])
		next := end + 1
		if end+1 < len(text) && text[end] == '\r' && text[end+1] == '\n' {
			next++
		}
		text = text[min(next, len(text)):]

		if len(cur) == 0 && (len(line) == 0 && !joining || len(line) > 0 && (line[0] == '#' || line[0] == '!')) {
			continue
		}
		slashes := 0
		for slashes < len(line) && line[len(line)-1-slashes] == '\\' {
			slashes++
		}
		joining = slashes%2 == 1
		if joining {
			line = line[:len(line)-1]
		}
		cur = append(cur, line...)
		if !joining {
			if len(cur) > 0 {
				lines = append(lines, cur)
			}
			cur = nil
		}
	}
	if len(cur) > 0 {
		lines = append(lines, cur)
	}
	return lines
}

func trimBlank(s []rune) []rune {
	for len(s) > 0 && strings.ContainsRune(" \t\f", s[0]) {
		s = s[1:]
	}
	return s
}

func unescape(s []rune) (string, error) {
	var out []uint16 // \u escapes are UTF-16 units: an emoji takes two
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			out = utf16.AppendRune(out, s[i])
			continue
		}
		i++
		switch s[i] {
		case 't':
			out = append(out, '\t')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 'f':
			out = append(out, '\f')
		case 'u':
			hex := string(s[i+1 : min(i+5, len(s))])
			n, err := strconv.ParseUint(hex, 16, 16)
			if err != nil || len(hex) != 4 {
				return "", errors.New(`malformed \u escape`)
			}
			out = append(out, uint16(n))
			i += 4
		default:
			out = utf16.AppendRune(out, s[i])
		}
	}
	for i := 0; i < len(out); i++ {
		if !utf16.IsSurrogate(rune(out[i])) {
			continue
		}
		if i+1 == len(out) || utf16.DecodeRune(rune(out[i]), rune(out[i+1])) == utf8.RuneError {
			return "", errors.New(`unpaired surrogate in \u escapes`)
		}
		i++
	}
	return string(utf16.Decode(out)), nil
}
