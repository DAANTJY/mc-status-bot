package discord

import "strings"

// Minecraft colour codes mapped to the ANSI colours Discord renders in ```ansi blocks.
var ansiColor = map[rune]string{
	'0': "30", '8': "30", // black, dark gray
	'1': "34", '9': "34", // blue
	'2': "32", 'a': "32", // green
	'3': "36", 'b': "36", // aqua
	'4': "31", 'c': "31", // red
	'5': "35", 'd': "35", // purple
	'6': "33", 'e': "33", // gold, yellow
	'7': "37", 'f': "37", // gray, white
}

// MOTDBlock renders a MOTD with § colour codes as a coloured Discord code block.
// It returns "" when there is no MOTD.
func MOTDBlock(formatted string) string {
	if strings.TrimSpace(formatted) == "" {
		return ""
	}
	var b strings.Builder
	rs := []rune(formatted)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		if r == '§' && i+1 < len(rs) {
			i++
			code := []rune(strings.ToLower(string(rs[i])))[0]
			switch {
			case ansiColor[code] != "":
				b.WriteString("\x1b[0;" + ansiColor[code] + "m") // a colour also resets bold/underline
			case code == 'l':
				b.WriteString("\x1b[1m")
			case code == 'n':
				b.WriteString("\x1b[4m")
			case code == 'r':
				b.WriteString("\x1b[0m")
			}
			continue
		}
		if r == '`' { // would close the code block
			r = '\''
		}
		b.WriteRune(r)
	}
	return "```ansi\n" + b.String() + "\x1b[0m\n```"
}
