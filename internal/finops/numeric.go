package finops

import (
	"fmt"
	"strings"
)

// MaxSafeInteger is the exact integer range shared by Go, JSON and JavaScript.
const MaxSafeInteger int64 = 1<<53 - 1

func numericAdd(a, b int64) (int64, error) {
	if a < 0 || b < 0 || a > MaxSafeInteger || b > MaxSafeInteger-a {
		return 0, ErrNumericRange
	}
	return a + b, nil
}
func numericError(err error) error {
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "integer overflow") {
		return fmt.Errorf("%w: aggregate exceeds exact integer range", ErrNumericRange)
	}
	return err
}
func validateTotals(t Totals) error {
	for _, p := range dimensions(t.Tokens) {
		if p != nil && (*p < 0 || *p > MaxSafeInteger) {
			return ErrNumericRange
		}
	}
	for _, n := range []int64{t.EstimatedUSDNanos, t.EstimatedCacheReadUSDNanos, t.SplitRecordedUSDNanos} {
		if n < 0 || n > MaxSafeInteger {
			return ErrNumericRange
		}
	}
	if t.EstimatedCacheReadUSDNanos > t.SplitRecordedUSDNanos || t.SplitRecordedUSDNanos > t.EstimatedUSDNanos || t.SplitUnrecordedUnits < 0 {
		return ErrNumericRange
	}
	for _, n := range t.Reported {
		if n < 0 || n > MaxSafeInteger {
			return ErrNumericRange
		}
	}
	return nil
}
