package vertical

import (
	"net"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ParsePrice parses an international price string ("€12,50", "1.299,00 €",
// "US $89.99", "1 234,56 ₽", "¥1,500", "CHF 45.00") into its numeric amount
// and ISO 4217 currency code. When no host hint is provided, ambiguous
// single-separator three-digit forms ("1,234" / "1.234") default to
// dot-decimal with comma thousands. Unknown currencies return currency == ""
// while keeping the parsed amount.
func ParsePrice(s string) (amount float64, currency string, ok bool) {
	return ParsePriceForHost(s, "")
}

// ParsePriceForHost parses a price string using the page host's TLD to
// disambiguate single-separator three-digit numbers ("1.234" under .de = 1234,
// under .co.uk = 1.234) and regional currency symbols ("¥" on .cn = CNY,
// "kr" on .no = NOK / .dk = DKK).
func ParsePriceForHost(s, host string) (amount float64, currency string, ok bool) {
	h := normalizeHost(host)
	amount, ok = parseNumberForHost(s, h)
	if !ok {
		return 0, "", false
	}
	return amount, detectCurrency(s, h), true
}

func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if h == "" {
		return ""
	}
	if stripped, _, err := net.SplitHostPort(h); err == nil {
		h = stripped
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

var commaDecimalTLDs = []string{
	".de", ".at", ".ch", ".es", ".it", ".nl",
	".pl", ".pt", ".br", ".ar", ".ru", ".tr",
}

func isCommaDecimalHost(host string) bool {
	for _, tld := range commaDecimalTLDs {
		if strings.HasSuffix(host, tld) {
			return true
		}
	}
	return false
}

// parseNumberForHost extracts and parses the first numeric run in s using the
// host TLD to disambiguate single-separator three-digit numbers.
func parseNumberForHost(s, host string) (float64, bool) {
	tok := extractNumberRun(s)
	if tok == "" {
		return 0, false
	}
	// Strip thousands spaces (ASCII space, NBSP, narrow NBSP).
	tok = strings.NewReplacer(" ", "", "\u00a0", "", "\u202f", "").Replace(tok)

	hasDot := strings.ContainsRune(tok, '.')
	hasComma := strings.ContainsRune(tok, ',')

	var normalized string
	switch {
	case !hasDot && !hasComma:
		normalized = tok
	case hasDot && hasComma:
		// Last separator is the decimal mark; the other is thousands.
		if strings.LastIndexByte(tok, ',') > strings.LastIndexByte(tok, '.') {
			normalized = strings.ReplaceAll(strings.ReplaceAll(tok, ".", ""), ",", ".")
		} else {
			normalized = strings.ReplaceAll(tok, ",", "")
		}
	default:
		sep := byte('.')
		if hasComma {
			sep = ','
		}
		normalized = disambiguateSingleSep(tok, sep, isCommaDecimalHost(host))
	}

	v, err := strconv.ParseFloat(normalized, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func disambiguateSingleSep(tok string, sep byte, commaDecimal bool) string {
	parts := strings.Split(tok, string(sep))
	if len(parts) > 2 {
		// Multiple occurrences of the same separator (e.g. 1.234.567) → thousands.
		return strings.ReplaceAll(tok, string(sep), "")
	}
	left, right := parts[0], parts[1]
	if len(right) != 3 || left == "0" {
		// 1-2 digits (or 4+ digits, or 0.xxx) → decimal separator.
		if sep == ',' {
			return left + "." + right
		}
		return tok
	}
	// Ambiguous single separator followed by exactly 3 digits: let locale decide.
	if sep == ',' {
		if commaDecimal {
			return left + "." + right
		}
		return left + right
	}
	// sep == '.'
	if commaDecimal {
		return left + right
	}
	return tok
}

// extractNumberRun returns the first contiguous numeric run in s, allowing
// internal '.', ',', and space/NBSP thousands separators followed by exactly
// three digits.
func extractNumberRun(s string) string {
	start := -1
	for i := 0; i < len(s); i++ {
		if isASCIIDigit(s[i]) {
			start = i
			break
		}
	}
	if start < 0 {
		return ""
	}
	i := start
	for i < len(s) {
		b := s[i]
		if isASCIIDigit(b) {
			i++
			continue
		}
		if (b == '.' || b == ',') && i+1 < len(s) && isASCIIDigit(s[i+1]) {
			i++
			continue
		}
		if step, ok := matchThousandsSpace(s[i:]); ok {
			i += step
			continue
		}
		break
	}
	return s[start:i]
}

// matchThousandsSpace matches a space/NBSP/narrow-NBSP followed by a 3-digit
// group not immediately followed by a 4th digit.
func matchThousandsSpace(s string) (int, bool) {
	r, sz := utf8.DecodeRuneInString(s)
	if r != ' ' && r != '\u00a0' && r != '\u202f' {
		return 0, false
	}
	rest := s[sz:]
	if len(rest) < 3 || !isASCIIDigit(rest[0]) || !isASCIIDigit(rest[1]) || !isASCIIDigit(rest[2]) {
		return 0, false
	}
	if len(rest) > 3 && isASCIIDigit(rest[3]) {
		return 0, false
	}
	return sz + 3, true
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

var multiCharPrefixes = [][2]string{
	{"US $", "USD"},
	{"US$", "USD"},
	{"CA $", "CAD"},
	{"CA$", "CAD"},
	{"AU $", "AUD"},
	{"AU$", "AUD"},
	{"A$", "AUD"},
	{"HK $", "HKD"},
	{"HK$", "HKD"},
	{"S$", "SGD"},
	{"R$", "BRL"},
	{"Kč", "CZK"},
	{"zł", "PLN"},
}

var isoCurrencies = map[string]bool{
	"USD": true, "EUR": true, "GBP": true, "JPY": true, "CHF": true,
	"CAD": true, "AUD": true, "INR": true, "KRW": true, "RUB": true,
	"BRL": true, "SEK": true, "NOK": true, "DKK": true, "PLN": true,
	"CZK": true, "CNY": true, "HKD": true, "SGD": true,
}

func detectCurrency(s, host string) string {
	// 1. Multi-character symbols / prefixes (word-bounded on the left).
	for _, mc := range multiCharPrefixes {
		if containsWordStart(s, mc[0]) {
			return mc[1]
		}
	}
	// 2. ISO 4217 codes as standalone tokens.
	for _, tok := range letterTokens(s) {
		if isoCurrencies[tok] {
			return tok
		}
	}
	// 3. Single currency symbols.
	switch {
	case strings.ContainsRune(s, '€'):
		return "EUR"
	case strings.ContainsRune(s, '£'):
		return "GBP"
	case strings.ContainsRune(s, '¥'), strings.ContainsRune(s, '￥'):
		if strings.HasSuffix(host, ".cn") {
			return "CNY"
		}
		return "JPY"
	case strings.ContainsRune(s, '₹'):
		return "INR"
	case strings.ContainsRune(s, '₩'):
		return "KRW"
	case strings.ContainsRune(s, '₽'):
		return "RUB"
	case strings.ContainsRune(s, '$'):
		return "USD"
	}
	// 4. Nordic "kr" as a standalone word (avoid matching inside words like "broken").
	for _, tok := range letterTokens(s) {
		if strings.EqualFold(tok, "kr") {
			switch {
			case strings.HasSuffix(host, ".no"):
				return "NOK"
			case strings.HasSuffix(host, ".dk"):
				return "DKK"
			default:
				return "SEK"
			}
		}
	}
	return ""
}

// containsWordStart reports whether needle occurs in s without an immediately
// preceding letter (so "USA$10" does not match "A$").
func containsWordStart(s, needle string) bool {
	for off := 0; off < len(s); {
		idx := strings.Index(s[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		if pos == 0 {
			return true
		}
		prev, _ := utf8.DecodeLastRuneInString(s[:pos])
		if !unicode.IsLetter(prev) {
			return true
		}
		off = pos + len(needle)
	}
	return false
}

// letterTokens splits s into contiguous Unicode letter runs.
func letterTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r)
	})
}
