// nosec GOSEC-G115 -- every narrowing conversion here runs after a bounds check

// Package intconv narrows integers without wrapping: a value outside the
// target type's range saturates at the nearest bound instead of wrapping
// around, so a count, offset or size that is too large reads as the maximum
// rather than as a small or negative number.
package intconv

import "math"

// Integer is any built-in integer type.
type Integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
}

// U32 converts v to uint32, saturating at 0 and math.MaxUint32.
func U32[T Integer](v T) uint32 {
	if v < 0 {
		return 0
	}
	return u32(uint64(v))
}

// U16 converts v to uint16, saturating at 0 and math.MaxUint16.
func U16[T Integer](v T) uint16 {
	if v < 0 {
		return 0
	}
	return u16(uint64(v))
}

// I32 converts v to int32, saturating at math.MinInt32 and math.MaxInt32.
func I32[T Integer](v T) int32 {
	if v < 0 {
		return i32(int64(v))
	}
	if uint64(v) > math.MaxInt32 {
		return math.MaxInt32
	}
	return i32(int64(v))
}

func u32(v uint64) uint32 {
	if v > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v)
}

func u16(v uint64) uint16 {
	if v > math.MaxUint16 {
		return math.MaxUint16
	}
	return uint16(v)
}

func i32(v int64) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < math.MinInt32 {
		return math.MinInt32
	}
	return int32(v)
}
