package console

import (
	"errors"
	"strings"
)

// Split breaks a command line into arguments for a container that has no
// shell to do it. It understands spaces, 'single quotes', "double quotes" and
// backslash escapes, and nothing else: no variables, globs or operators, since
// nothing would expand them.
func Split(s string) ([]string, error) {
	var (
		args    []string
		cur     strings.Builder
		inArg   bool
		quote   rune // 0, '\'' or '"'
		escaped bool
	)
	for _, c := range s {
		switch {
		case escaped:
			cur.WriteRune(c)
			escaped = false
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case quote == '"':
			switch c {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				cur.WriteRune(c)
			}
		case c == '\\':
			escaped, inArg = true, true
		case c == '\'' || c == '"':
			quote, inArg = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteRune(c)
			inArg = true
		}
	}
	if quote != 0 {
		return nil, errors.New("the command has a quote that is never closed")
	}
	if escaped {
		return nil, errors.New("the command ends with a backslash")
	}
	if inArg {
		args = append(args, cur.String())
	}
	if len(args) == 0 {
		return nil, errors.New("the command is empty")
	}
	return args, nil
}

// program is the part of a command that is safe to log: its first word that
// is not a VAR=value assignment, if it looks like a program name. Arguments
// are never logged, since they can hold passwords.
func program(command string) string {
	for f := range strings.FieldsSeq(command) {
		if strings.Contains(f, "=") {
			continue
		}
		if len(f) <= 64 && strings.Trim(f, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./+-") == "" {
			return f
		}
		break
	}
	return "(command)"
}
