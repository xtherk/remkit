package svc

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ChoiceOption represents one selectable option in an interactive prompt.
type ChoiceOption struct {
	Value string
	Label string
}

// Prompter handles interactive terminal Q&A with defaults and validation.
type Prompter struct {
	in  *bufio.Reader
	out io.Writer
}

func NewPrompter(in io.Reader, out io.Writer) *Prompter {
	return &Prompter{
		in:  bufio.NewReader(in),
		out: out,
	}
}

func (p *Prompter) readLine() (string, error) {
	line, err := p.in.ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// String prompts for a string value with an optional default.
func (p *Prompter) String(label, defaultVal string) string {
	if defaultVal != "" {
		fmt.Fprintf(p.out, "%s [%s]: ", label, defaultVal)
	} else {
		fmt.Fprintf(p.out, "%s: ", label)
	}
	val, err := p.readLine()
	if err != nil || val == "" {
		return defaultVal
	}
	return val
}

// RequiredString loops until a non-empty value is provided.
func (p *Prompter) RequiredString(label, defaultVal string) string {
	for {
		val := p.String(label, defaultVal)
		if strings.TrimSpace(val) != "" {
			return strings.TrimSpace(val)
		}
		fmt.Fprintln(p.out, "  [!] This value is required.")
	}
}

// YesNo prompts for a boolean answer.
func (p *Prompter) YesNo(label string, defaultYes bool) bool {
	hint := "y/N"
	if defaultYes {
		hint = "Y/n"
	}
	for {
		fmt.Fprintf(p.out, "%s [%s]: ", label, hint)
		val, err := p.readLine()
		if err != nil || val == "" {
			return defaultYes
		}
		switch strings.ToLower(val) {
		case "y", "yes", "1", "true":
			return true
		case "n", "no", "0", "false":
			return false
		default:
			fmt.Fprintln(p.out, "  [!] Please enter y or n.")
		}
	}
}

// Choice displays numbered options and returns the selected option's Value.
func (p *Prompter) Choice(label string, options []ChoiceOption, defaultIdx int) string {
	if len(options) == 0 {
		return ""
	}
	if defaultIdx < 0 || defaultIdx >= len(options) {
		defaultIdx = 0
	}
	fmt.Fprintln(p.out, label)
	for i, opt := range options {
		mark := " "
		if i == defaultIdx {
			mark = "*"
		}
		fmt.Fprintf(p.out, "  %s %d) %s\n", mark, i+1, opt.Label)
	}
	for {
		fmt.Fprintf(p.out, "Select [1-%d, default %d]: ", len(options), defaultIdx+1)
		raw, err := p.readLine()
		if err != nil || raw == "" {
			return options[defaultIdx].Value
		}
		if idx, convErr := strconv.Atoi(raw); convErr == nil && idx >= 1 && idx <= len(options) {
			return options[idx-1].Value
		}
		for _, opt := range options {
			if strings.EqualFold(raw, opt.Value) {
				return opt.Value
			}
		}
		fmt.Fprintf(p.out, "  [!] Please enter a number between 1 and %d.\n", len(options))
	}
}

// ListenAddr prompts for a host:port listen address and checks whether the port is free.
// When the port is already in use, it warns the user and suggests the next available port.
func (p *Prompter) ListenAddr(label, defaultAddr string, checkPort bool) string {
	curDefault := defaultAddr
	for {
		addr := p.String(label, curDefault)
		if _, _, err := ValidateListenAddr(addr); err != nil {
			fmt.Fprintf(p.out, "  [!] %v\n", err)
			continue
		}
		if !checkPort {
			return addr
		}
		if err := CheckPortAvailable(addr); err != nil {
			fmt.Fprintf(p.out, "  [!] Port %s is already in use (%v).\n", addr, err)
			if suggested, ok := FindNextAvailablePort(addr, 50); ok {
				fmt.Fprintf(p.out, "  [!] Please choose another port (suggested available address: %s).\n", suggested)
				curDefault = suggested
			} else {
				fmt.Fprintln(p.out, "  [!] Please choose another available port.")
			}
			if p.YesNo("Use a different port?", true) {
				continue
			}
			fmt.Fprintf(p.out, "  [WARN] Keeping %s despite port conflict.\n", addr)
			return addr
		}
		fmt.Fprintf(p.out, "  [OK] Port %s is available.\n", addr)
		return addr
	}
}
