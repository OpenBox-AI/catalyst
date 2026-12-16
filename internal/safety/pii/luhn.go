package pii

// luhn reports whether a digit string passes the Luhn checksum.
func luhn(digits string) bool {
	if len(digits) < 2 {
		return false
	}
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		c := digits[i]
		if c < '0' || c > '9' {
			return false
		}
		d := int(c - '0')
		if double {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		double = !double
	}
	return sum%10 == 0
}

// cardIIN reports an issuer prefix of a major card network: Visa 4,
// Mastercard 51–55 and 2221–2720, American Express 34/37, Discover 6011/65.
func cardIIN(d string) bool {
	if len(d) < 4 {
		return false
	}
	two := int(d[0]-'0')*10 + int(d[1]-'0')
	four := two*100 + int(d[2]-'0')*10 + int(d[3]-'0')
	switch {
	case d[0] == '4':
		return true
	case two >= 51 && two <= 55:
		return true
	case four >= 2221 && four <= 2720:
		return true
	case two == 34 || two == 37:
		return true
	case four == 6011 || two == 65:
		return true
	}
	return false
}
