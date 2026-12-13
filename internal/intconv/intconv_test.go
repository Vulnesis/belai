package intconv

import (
	"math"
	"testing"
)

func TestSaturates(t *testing.T) {
	if got := U32(-1); got != 0 {
		t.Errorf("U32(-1) = %d", got)
	}
	if got := U32(uint64(math.MaxUint32) + 1); got != math.MaxUint32 {
		t.Errorf("U32(max+1) = %d", got)
	}
	if got := U32(42); got != 42 {
		t.Errorf("U32(42) = %d", got)
	}
	if got := U16(70000); got != math.MaxUint16 {
		t.Errorf("U16(70000) = %d", got)
	}
	if got := U16(int8(-3)); got != 0 {
		t.Errorf("U16(-3) = %d", got)
	}
	if got := I32(int64(math.MinInt32) - 1); got != math.MinInt32 {
		t.Errorf("I32(min-1) = %d", got)
	}
	if got := I32(uint64(math.MaxUint64)); got != math.MaxInt32 {
		t.Errorf("I32(maxuint64) = %d", got)
	}
	if got := I32(-7); got != -7 {
		t.Errorf("I32(-7) = %d", got)
	}
}
