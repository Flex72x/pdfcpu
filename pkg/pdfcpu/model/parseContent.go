/*
Copyright 2020 The pdfcpu Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package model

import (
	"errors"
	"strings"
	"unicode"

	"github.com/pdfcpu/pdfcpu/pkg/log"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/types"
)

var (
	errPageContentCorrupt  = errors.New("corrupt page content")
	errTJExpressionCorrupt = errors.New("corrupt TJ expression")
	errBIExpressionCorrupt = errors.New("corrupt BI expression")
)

func whitespaceOrEOL(c rune) bool {
	return unicode.IsSpace(c) || c == 0x0A || c == 0x0D || c == 0x00
}

func whitespaceOrEOLOrClosingBracket(c rune) bool {
	return unicode.IsSpace(c) || c == 0x0A || c == 0x0D || c == 0x00 || c == 0x5D
}

// skipDict skips the dictionary at the start of l. Literal and hexadecimal
// strings are skipped as tokens, so "<<", ">>" and parentheses inside them do
// not change the dictionary nesting.
func skipDict(l *string) error {
	s := *l
	if !strings.HasPrefix(s, "<<") {
		return ErrDictionaryCorrupt
	}
	s = s[2:]
	depth := 1
	for depth > 0 {
		i := strings.IndexAny(s, "<>(%")
		if i < 0 {
			return ErrDictionaryCorrupt
		}
		s = s[i:]
		switch {
		case s[0] == '%':
			s, _ = positionToNextEOL(s)
		case strings.HasPrefix(s, "<<"):
			depth++
			s = s[2:]
		case strings.HasPrefix(s, ">>"):
			depth--
			s = s[2:]
		case s[0] == '(':
			if err := skipStringLiteral(&s); err != nil {
				return err
			}
		case s[0] == '<':
			if err := skipHexStringLiteral(&s); err != nil {
				return err
			}
		default:
			s = s[1:]
		}
	}
	*l = s
	return nil
}

// skipStringLiteral skips the literal string at the start of l.
// Unescaped parentheses inside it are balanced (PDF 32000-1, 7.3.4.2).
func skipStringLiteral(l *string) error {
	s := *l
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				*l = s[i+1:]
				return nil
			}
		}
	}
	return errStringLiteralCorrupt
}

func skipHexStringLiteral(l *string) error {
	s := *l
	i := strings.Index(s, ">")
	if i < 0 {
		return errHexLiteralCorrupt
	}
	s = s[i+1:]
	*l = s
	return nil
}

func skipTJ(l *string) error {
	// Each element shall be either a string or a number.
	s := *l
	for {
		s = strings.TrimLeftFunc(s, whitespaceOrEOL)
		if len(s) == 0 {
			return errTJExpressionCorrupt
		}
		switch s[0] {
		case ']':
			s = s[1:]
			*l = s
			return nil
		case '(':
			if err := skipStringLiteral(&s); err != nil {
				return err
			}
			continue
		case '<':
			if err := skipHexStringLiteral(&s); err != nil {
				return err
			}
			continue
		}
		i, _ := positionToNextWhitespaceOrChar(s, "<(]")
		if i < 0 {
			return errTJExpressionCorrupt
		}
		s = s[i:]
	}
}

func lookupEI(l *string) (int, error) {
	s := *l
	//fmt.Printf("\n%s\n", hex.Dump([]byte(s)))
	for i := 2; i <= len(s)-2; i++ {
		if s[i:i+2] != "EI" {
			continue
		}
		j := i + 2
		ws := 0
		for j < len(s) && whitespaceOrEOL(rune(s[j])) {
			j++
			ws++
		}
		switch {
		case j == len(s):
			return i, nil
		case ws >= 1 && s[j] == 'Q':
			return i, nil
		}
	}
	return 0, errBIExpressionCorrupt
}

func contentResourceName(name string) string {
	decoded, err := types.DecodeName(name)
	if err != nil {
		return name
	}
	return decoded
}

func skipBIColorSpaceArray(s string, prn PageResourceNames) (string, error) {
	s = s[1:]
	for {
		s, _ = trimLeftSpace(s, false)
		if len(s) == 0 {
			return "", errBIExpressionCorrupt
		}
		var err error
		switch s[0] {
		case ']':
			return s[1:], nil
		case '(':
			err = skipStringLiteral(&s)
		case '<':
			err = skipHexStringLiteral(&s)
		case '/':
			s, err = skipBIColorSpaceName(s, prn)
		default:
			index, _ := positionToNextWhitespaceOrChar(s, "/[]<>()%")
			if index <= 0 {
				return "", errBIExpressionCorrupt
			}
			s = s[index:]
		}
		if err != nil {
			return "", err
		}
	}
}

func skipBIColorSpaceName(s string, prn PageResourceNames) (string, error) {
	s, _ = trimLeftSpace(s, false)
	if strings.HasPrefix(s, "[") {
		return skipBIColorSpaceArray(s, prn)
	}
	if len(s) < 2 || s[0] != '/' {
		return "", errBIExpressionCorrupt
	}
	s = s[1:]
	i, _ := positionToNextWhitespaceOrChar(s, "/[]<>()%")
	if i < 0 {
		return "", errBIExpressionCorrupt
	}
	name := contentResourceName(s[:i])
	if !types.MemberOf(name, []string{"DeviceGray", "DeviceRGB", "DeviceCMYK", "Indexed", "G", "RGB", "CMYK", "I"}) {
		prn["ColorSpace"][name] = true
	}
	return s[i:], nil
}

func skipBI(l *string, prn PageResourceNames) error {
	s := *l
	//fmt.Printf("skipBI <%s>\n", s)
	for {
		s = strings.TrimLeftFunc(s, whitespaceOrEOLOrClosingBracket)
		if len(s) == 0 {
			return errBIExpressionCorrupt
		}
		if len(s) > 2 && strings.HasPrefix(s, "ID") && whitespaceOrEOL(rune(s[2])) {
			i, err := lookupEI(&s)
			if err != nil {
				return err
			}
			s = s[i+2:]
			break
		}
		if s[0] == '/' {
			s = s[1:]
			i, _ := positionToNextWhitespaceOrChar(s, "/")
			if i < 0 {
				return errBIExpressionCorrupt
			}
			token := s[:i]
			if token == "CS" || token == "ColorSpace" {
				s1, err := skipBIColorSpaceName(s[i:], prn)
				if err != nil {
					return err
				}
				s = s1
				continue
			}
			s = s[i:]
			continue
		}
		i, _ := positionToNextWhitespaceOrChar(s, "/]")
		if i < 0 {
			return errBIExpressionCorrupt
		}
		s = s[i:]
	}
	*l = s
	return nil
}

func skipInlineImage(l *string, prn PageResourceNames) (bool, error) {
	s := *l
	if !strings.HasPrefix(s, "BI") {
		return false, nil
	}
	if len(s) == 2 {
		return false, errBIExpressionCorrupt
	}
	if s[2] != '/' && !whitespaceOrEOL(rune(s[2])) {
		return false, nil
	}
	s = s[2:]
	if err := skipBI(&s, prn); err != nil {
		return false, err
	}
	*l = s
	return true, nil
}

func positionToNextContentToken(line *string, prn PageResourceNames) (bool, error) {
	l := *line
	for {
		l = strings.TrimLeftFunc(l, whitespaceOrEOL)
		if len(l) == 0 {
			// whitespace or eol only
			return true, nil
		}
		if l[0] == '%' {
			// Skip comment.
			l, _ = positionToNextEOL(l)
			continue
		}

		if l[0] == '[' {
			// Skip TJ expression:
			// [()...()] TJ
			// [<>...<>] TJ
			if err := skipTJ(&l); err != nil {
				return true, err
			}
			continue
		}
		if l[0] == '(' {
			// Skip text strings as in TJ, Tj, ', " expressions
			if err := skipStringLiteral(&l); err != nil {
				return true, err
			}
			continue
		}
		if l[0] == '<' {
			// Skip hex strings as in TJ, Tj, ', " expressions
			if err := skipHexStringLiteral(&l); err != nil {
				return true, err
			}
			continue
		}
		ok, err := skipInlineImage(&l, prn)
		if err != nil {
			return true, err
		}
		if ok {
			continue
		}
		*line = l
		return false, nil
	}
}

func nextContentToken(pre string, line *string, prn PageResourceNames) (string, error) {
	// A comment delimiter ends a token even when no whitespace precedes it.
	const tokenDelimiters = "/[(<%"
	if noBuf(line) {
		return "", nil
	}
	l := pre + *line
	t := ""

	//log.Parse.Printf("nextContentToken: start buf= <%s>\n", *line)

	// Skip Tj, TJ and inline images.
	done, err := positionToNextContentToken(&l, prn)
	if err != nil {
		return t, err
	}
	if done {
		return "", nil
	}

	if l[0] == '/' {
		l1 := l[1:]
		i, _ := positionToNextWhitespaceOrChar(l1, tokenDelimiters)
		if i < 0 {
			*line = ""
			return t, errPageContentCorrupt
		}
		// i == 0 is the valid empty name "/" (PDF 32000-1, 7.3.5), emitted by some producers e.g. "BT/ -1 Tf".
		t = l1[:i]
		l1 = l1[i:]
		l1 = strings.TrimLeftFunc(l1, whitespaceOrEOL)
		if !strings.HasPrefix(l1, "<<") {
			t = "/" + contentResourceName(t)
			*line = l1
			return t, nil
		}
		if err := skipDict(&l1); err != nil {
			return t, err
		}
		*line = l1
		if t == "" {
			return "/", nil
		}
		return t, nil
	}

	i, _ := positionToNextWhitespaceOrChar(l, tokenDelimiters)
	if i <= 0 {
		*line = ""
		return l, nil
	}
	t = l[:i]
	l = l[i:]
	if strings.HasPrefix(l, "<<") {
		if err := skipDict(&l); err != nil {
			return t, err
		}
	}
	*line = l
	return t, nil
}

func colorSpace(s, name string, prn PageResourceNames) bool {
	if strings.HasPrefix(s, "cs") || strings.HasPrefix(s, "CS") {
		if !types.MemberOf(name, []string{"DeviceGray", "DeviceRGB", "DeviceCMYK", "Pattern"}) {
			prn["ColorSpace"][name] = true
			if log.ParseEnabled() {
				log.Parse.Printf("ColorSpace[%s]\n", name)
			}
		}
		return true
	}
	return false
}

func resourceNameAtPos1(s, name string, prn PageResourceNames) (string, bool) {
	if colorSpace(s, name, prn) {
		return s[2:], true
	}

	if strings.HasPrefix(s, "gs") {
		prn["ExtGState"][name] = true
		if log.ParseEnabled() {
			log.Parse.Printf("ExtGState[%s]\n", name)
		}
		return s[2:], true
	}

	if strings.HasPrefix(s, "Do") {
		prn["XObject"][name] = true
		if log.ParseEnabled() {
			log.Parse.Printf("XObject[%s]\n", name)
		}
		return s[2:], true
	}

	if strings.HasPrefix(s, "sh") {
		prn["Shading"][name] = true
		if log.ParseEnabled() {
			log.Parse.Printf("Shading[%s]\n", name)
		}
		return s[2:], true
	}

	if strings.HasPrefix(s, "scn") || strings.HasPrefix(s, "SCN") {
		prn["Pattern"][name] = true
		if log.ParseEnabled() {
			log.Parse.Printf("Pattern[%s]\n", name)
		}
		return s[3:], true
	}

	if strings.HasPrefix(s, "ri") || strings.HasPrefix(s, "MP") {
		return s[2:], true
	}

	if strings.HasPrefix(s, "BMC") {
		return s[3:], true
	}

	return "", false
}

func resourceNameAtPos2(s, name string, prn PageResourceNames) (string, bool) {
	switch s {
	case "Tf":
		prn["Font"][name] = true
		if log.ParseEnabled() {
			log.Parse.Printf("Font[%s]\n", name)
		}
		return "", true
	case "BDC", "DP":
		prn["Properties"][name] = true
		if log.ParseEnabled() {
			log.Parse.Printf("Properties[%s]\n", name)
		}
		return "", true
	}
	return "", false
}

func parseContent(s string) (PageResourceNames, error) {
	var (
		pre  string
		name string
		n    bool
		ok   bool
	)
	prn := NewPageResourceNames()

	//fmt.Printf("parseContent:\n%s\n", hex.Dump([]byte(s)))

	for pos := 0; ; {
		t, err := nextContentToken(pre, &s, prn)
		pre = ""
		if log.ParseEnabled() {
			log.Parse.Printf("t = <%s>\n", t)
		}
		if err != nil {
			return nil, err
		}
		if t == "" {
			return prn, nil
		}

		if t[0] == '/' {
			name = t[1:]
			if n {
				pos++
			} else {
				n = true
				pos = 0
			}
			if log.ParseEnabled() {
				log.Parse.Printf("name=%s\n", name)
			}
			continue
		}

		if !n {
			if log.ParseEnabled() {
				log.Parse.Printf("skip:%s\n", t)
			}
			continue
		}

		pos++
		if pos == 1 {
			if pre, ok = resourceNameAtPos1(t, name, prn); ok {
				n = false
			}
			continue
		}
		if pos == 2 {
			if pre, ok = resourceNameAtPos2(t, name, prn); ok {
				n = false
			}
			continue
		}
		ShowSkipped("corrupt page content")
		n = false
		if log.ParseEnabled() {
			log.Parse.Printf("skip:%s\n", t)
		}
		//return nil, errPageContentCorrupt
	}
}
