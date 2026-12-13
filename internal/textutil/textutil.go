// Package textutil measures and orders user-facing text.
package textutil

import (
	"sync"
	"unicode"
	"unicode/utf16"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Length counts UTF-16 code units, as HTML minlength and maxlength do, so a
// server-side limit agrees with the form that enforces it in the browser.
func Length(value string) int {
	n := 0
	for _, r := range value {
		n += utf16.RuneLen(r)
	}
	return n
}

// Truncate keeps at most limit runes of value; invalid UTF-8 becomes
// replacement characters.
func Truncate(value string, limit int) string {
	runes := []rune(value)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}

// A Collator keeps iteration buffers, so each comparison takes its own.
var (
	collator = collators()
	// naturalCollator sorts "map2" before "map10".
	naturalCollator = collators(collate.IgnoreCase, collate.IgnoreDiacritics, collate.Numeric)
)

func collators(options ...collate.Option) *sync.Pool {
	return &sync.Pool{New: func() any { return collate.New(language.Und, options...) }}
}

// Compare orders names for display with the root collation.
func Compare(left, right string) int {
	c := collator.Get().(*collate.Collator)
	defer collator.Put(c)
	return c.CompareString(left, right)
}

// collate.Numeric skips the length of an all-zero number, so the dot in
// map0.dat sorts it after map10.dat. Appending 1 maps n to 10n+1, keeping
// the order and making every number nonzero.
func numericName(buf []byte, name string) []byte {
	start, inNumber := 0, false
	for i, r := range name {
		digit := unicode.IsDigit(r)
		if inNumber && !digit {
			buf = append(buf, name[start:i]...)
			buf = append(buf, '1')
			start = i
		}
		inNumber = digit
	}
	buf = append(buf, name[start:]...)
	if inNumber {
		buf = append(buf, '1')
	}
	return buf
}

// CompareNatural orders file names: case and accents ignored, digit runs
// compared as numbers.
func CompareNatural(left, right string) int {
	c := naturalCollator.Get().(*collate.Collator)
	defer naturalCollator.Put(c)
	return c.Compare(numericName(nil, left), numericName(nil, right))
}

// NaturalKeys returns sort keys that order bytewise like CompareNatural, for
// sorting many names without collating each pair again.
func NaturalKeys(values []string) [][]byte {
	c := naturalCollator.Get().(*collate.Collator)
	defer naturalCollator.Put(c)
	// One buffer holds every key: later keys are appended past earlier ones,
	// or into a new array that leaves them intact.
	var buffer collate.Buffer
	var name []byte
	keys := make([][]byte, len(values))
	for index, value := range values {
		name = numericName(name[:0], value)
		key := c.Key(&buffer, name)
		keys[index] = key[:len(key):len(key)]
	}
	return keys
}
