package pii

// ibanLength is the IBAN length per country (ISO 13616 registry).
var ibanLength = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28, "BA": 20, "BE": 16, "BG": 22, "BH": 22, "BR": 29, "BY": 28, "CH": 21, "CR": 22,
	"CY": 28, "CZ": 24, "DE": 22, "DK": 18, "DO": 28, "EE": 20, "EG": 29, "ES": 24, "FI": 18, "FO": 18, "FR": 27, "GB": 22, "GE": 22,
	"GI": 23, "GL": 18, "GR": 27, "GT": 28, "HR": 21, "HU": 28, "IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27, "JO": 30, "KW": 30,
	"KZ": 20, "LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21, "MC": 27, "MD": 24, "ME": 22, "MK": 19, "MR": 27, "MT": 31,
	"MU": 30, "NL": 18, "NO": 15, "PK": 24, "PL": 28, "PS": 29, "PT": 25, "QA": 29, "RO": 24, "RS": 22, "SA": 24, "SC": 31, "SE": 24,
	"SI": 19, "SK": 24, "SM": 27, "ST": 25, "SV": 28, "TL": 23, "TN": 24, "TR": 26, "UA": 29, "VA": 22, "VG": 24, "XK": 20,
}

// validIBAN checks a compact IBAN: known country, its length, check digits,
// alphanumeric body and mod-97 = 1.
func validIBAN(s string) bool {
	if len(s) < 5 {
		return false
	}
	want, ok := ibanLength[s[:2]]
	if !ok || len(s) != want || s[2] < '0' || s[2] > '9' || s[3] < '0' || s[3] > '9' {
		return false
	}
	rearranged := s[4:] + s[:4]
	rem := 0
	for i := 0; i < len(rearranged); i++ {
		c := rearranged[i]
		switch {
		case c >= '0' && c <= '9':
			rem = (rem*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			v := int(c-'A') + 10
			rem = (rem*100 + v) % 97
		default:
			return false
		}
	}
	return rem == 1
}

// ibanAt reads an IBAN starting at the beginning of s, allowing single
// spaces between groups, and returns it compacted.
func ibanAt(s string) (string, bool) {
	iban, _, ok := ibanRead(s)
	return iban, ok
}

// ibanRead is ibanAt that also returns how many bytes of s the IBAN spans.
func ibanRead(s string) (iban string, n int, ok bool) {
	if len(s) < 4 {
		return "", 0, false
	}
	want, known := ibanLength[s[:2]]
	if !known {
		return "", 0, false
	}
	b := make([]byte, 0, want)
	for n < len(s) && len(b) < want {
		c := s[n]
		switch {
		case c == ' ' && n > 0 && s[n-1] != ' ':
		case (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z'):
			b = append(b, c)
		default:
			return "", 0, false
		}
		n++
	}
	if len(b) != want {
		return "", 0, false
	}
	return string(b), n, validIBAN(string(b))
}
