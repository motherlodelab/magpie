package vertical_test

import (
	"math"
	"testing"

	"github.com/motherlodelab/magpie/vertical"
)

func TestParsePrice_Table(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		in       string
		host     string
		wantAmt  float64
		wantCurr string
		wantOK   bool
	}{
		// European / comma-decimal formats
		{"euro comma decimal prefix", "€12,50", "", 12.50, "EUR", true},
		{"euro dot thousands comma decimal suffix", "1.299,00 €", "", 1299.00, "EUR", true},
		{"euro plain dot thousands comma decimal", "1.299,00", "", 1299.00, "", true},
		{"rub space thousands comma decimal", "1 234,56 ₽", "", 1234.56, "RUB", true},
		{"rub nbsp thousands comma decimal", "1\u00a0234,56 ₽", "", 1234.56, "RUB", true},
		{"brl prefix R$", "R$ 1.234,56", "", 1234.56, "BRL", true},
		{"pln zloty suffix", "49,90 zł", "", 49.90, "PLN", true},
		{"czk koruna space thousands", "1 290 Kč", "", 1290, "CZK", true},

		// Dot-decimal / Anglo / Asian formats
		{"gbp dot decimal", "£9.99", "", 9.99, "GBP", true},
		{"jpy comma thousands", "¥1,500", "", 1500, "JPY", true},
		{"jpy fullwidth yen", "￥34,800", "", 34800, "JPY", true},
		{"cny via cn host hint", "¥1,500", "shop.cn", 1500, "CNY", true},
		{"chf iso prefix", "CHF 45.00", "", 45.00, "CHF", true},
		{"usd comma thousands dot decimal", "1,299.00", "", 1299.00, "", true},
		{"inr rupee symbol", "₹1,499.00", "", 1499.00, "INR", true},
		{"krw won integer", "₩25,000", "", 25000, "KRW", true},

		// Multi-char dollar prefixes (must beat bare $)
		{"us dollar prefix", "US $89.99", "", 89.99, "USD", true},
		{"ca dollar prefix spaced", "CA $42.50", "", 42.50, "CAD", true},
		{"ca dollar prefix tight", "CA$42.50", "", 42.50, "CAD", true},
		{"au dollar prefix A$", "A$35.00", "", 35.00, "AUD", true},
		{"au dollar prefix AU$", "AU$35.00", "", 35.00, "AUD", true},
		{"hk dollar prefix", "HK$120.00", "", 120.00, "HKD", true},
		{"sg dollar prefix", "S$19.90", "", 19.90, "SGD", true},

		// Nordic kr with host disambiguation
		{"sek kr default", "199 kr", "", 199, "SEK", true},
		{"nok kr host hint", "199 kr", "butikk.no", 199, "NOK", true},
		{"dkk kr host hint", "199 kr.", "shop.dk", 199, "DKK", true},
		{"kr inside word does not match", "broken 50", "", 50, "", true},

		// ISO 4217 codes
		{"iso eur suffix", "45.00 EUR", "", 45.00, "EUR", true},
		{"iso cad prefix", "CAD 12.95", "", 12.95, "CAD", true},
		{"iso aud prefix", "AUD 88.00", "", 88.00, "AUD", true},
		{"iso sek suffix", "299 SEK", "", 299, "SEK", true},
		{"iso cny prefix", "CNY 188.00", "", 188.00, "CNY", true},

		// Multiple thousands groups (unambiguous)
		{"multi dot thousands", "1.234.567 €", "", 1234567, "EUR", true},
		{"multi comma thousands", "$1,234,567", "", 1234567, "USD", true},

		// No separator integer
		{"plain integer with currency", "¥500", "", 500, "JPY", true},

		// Unknown currency keeps amount, omits currency
		{"unmapped code keeps amount", "XYZ 49.00", "", 49.00, "", true},
		{"unmapped symbol keeps amount", "¤49.00", "", 49.00, "", true},

		// Unparseable returns ok=false
		{"no digits", "Currently unavailable", "", 0, "", false},
		{"empty string", "", "", 0, "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var (
				amt  float64
				curr string
				ok   bool
			)
			if tc.host == "" {
				amt, curr, ok = vertical.ParsePrice(tc.in)
			} else {
				amt, curr, ok = vertical.ParsePriceForHost(tc.in, tc.host)
			}
			if ok != tc.wantOK {
				t.Fatalf("ParsePrice(%q, host=%q) ok = %v, want %v (amt=%v, curr=%q)", tc.in, tc.host, ok, tc.wantOK, amt, curr)
			}
			if !tc.wantOK {
				return
			}
			if math.Abs(amt-tc.wantAmt) > 1e-9 {
				t.Errorf("ParsePrice(%q, host=%q) amount = %v, want %v", tc.in, tc.host, amt, tc.wantAmt)
			}
			if curr != tc.wantCurr {
				t.Errorf("ParsePrice(%q, host=%q) currency = %q, want %q", tc.in, tc.host, curr, tc.wantCurr)
			}
		})
	}
}

func TestParsePrice_HostHintAmbiguous(t *testing.T) {
	t.Parallel()
	// Single separator followed by exactly 3 digits at the end is ambiguous
	// without locale context:
	//   - Comma-decimal TLDs (.de, .at, .ch, .es, .it, .nl, .pl, .pt, .br, .ar, .ru, .tr):
	//     '.' is thousands (1.234 → 1234) and ',' is decimal (1,234 → 1.234).
	//   - Dot-decimal TLDs (.uk, .us, .ca, .au, .ie, .nz, .in, .jp, .cn, .kr) and no hint:
	//     '.' is decimal (1.234 → 1.234) and ',' is thousands (1,234 → 1234).
	cases := []struct {
		name    string
		in      string
		host    string
		wantAmt float64
	}{
		{"dot-3 under .de is thousands", "1.234", "shop.de", 1234},
		{"dot-3 under .uk is decimal", "1.234", "shop.co.uk", 1.234},
		{"dot-3 under no hint is decimal", "1.234", "", 1.234},
		{"comma-3 under .de is decimal", "1,234", "shop.de", 1.234},
		{"comma-3 under .uk is thousands", "1,234", "shop.co.uk", 1234},
		{"comma-3 under no hint is thousands", "1,234", "", 1234},
		{"12.345 under .de is thousands", "12.345", "www.amazon.de", 12345},
		{"12.345 under no hint is decimal", "12.345", "", 12.345},
		{"dot-3 under .br is thousands", "2.500", "loja.com.br", 2500},
		{"dot-3 under .jp is decimal", "2.500", "amazon.co.jp", 2.5},
		{"zero leading dot-3 is always decimal even under .de", "0.123", "shop.de", 0.123},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			amt, _, ok := vertical.ParsePriceForHost(tc.in, tc.host)
			if !ok {
				t.Fatalf("ParsePriceForHost(%q, %q) ok = false, want true", tc.in, tc.host)
			}
			if math.Abs(amt-tc.wantAmt) > 1e-9 {
				t.Errorf("ParsePriceForHost(%q, %q) = %v, want %v", tc.in, tc.host, amt, tc.wantAmt)
			}
		})
	}
}

func TestParsePrice_LegacyGolden(t *testing.T) {
	t.Parallel()
	amt, curr, ok := vertical.ParsePrice("US $89.99")
	if !ok || math.Abs(amt-89.99) > 1e-9 || curr != "USD" {
		t.Fatalf(`ParsePrice("US $89.99") = (%v, %q, %v), want (89.99, "USD", true)`, amt, curr, ok)
	}
}
