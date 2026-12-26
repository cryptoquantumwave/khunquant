// Package ta provides technical analysis indicators, computed with TA-Lib
// (https://ta-lib.org) in pure Go. Each function returns one value per bar from the
// first bar that has one, and nil when the input is too short for the requested period.
package ta

import (
	"math"

	talib "ta-lib.github.io/go"
)

// core keeps TA-Lib's default settings, so every goroutine can share it.
var core = talib.NewCore()

// compute runs one TA-Lib function over n bars and returns the values it produced.
func compute(n int, call func(last int, out []float64) (talib.OutRange, error)) []float64 {
	out := make([]float64, n)
	r, err := call(n-1, out)
	if err != nil || r.NBElement == 0 {
		return nil
	}
	return out[:r.NBElement]
}

// SMA returns the Simple Moving Average over the given period.
// Returns nil if len(data) < period.
func SMA(data []float64, period int) []float64 {
	if period <= 0 || len(data) < period {
		return nil
	}
	return compute(len(data), func(last int, out []float64) (talib.OutRange, error) {
		return core.SMA(0, last, data, period, out)
	})
}

// EMA returns the Exponential Moving Average over the given period,
// seeded with the SMA of the first period values.
// Returns nil if len(data) < period.
func EMA(data []float64, period int) []float64 {
	if period <= 0 || len(data) < period {
		return nil
	}
	return compute(len(data), func(last int, out []float64) (talib.OutRange, error) {
		return core.EMA(0, last, data, period, out)
	})
}

// RSI returns the Relative Strength Index over the given period (typically 14, at least 2).
// It is 50 while the price has not moved.
// Returns nil if len(data) <= period.
func RSI(data []float64, period int) []float64 {
	if period <= 0 || len(data) <= period {
		return nil
	}
	return compute(len(data), func(last int, out []float64) (talib.OutRange, error) {
		return core.RSI(0, last, data, period, out)
	})
}

// MACDResult holds the three MACD lines.
type MACDResult struct {
	MACD      []float64 // fast EMA - slow EMA
	Signal    []float64 // EMA of MACD
	Histogram []float64 // MACD - Signal
}

// MACD returns the Moving Average Convergence Divergence indicator.
// Standard parameters: fast=12, slow=26, signal=9.
// Each EMA starts from its own SMA, as charting platforms do.
// Returns nil MACDResult if data is too short.
func MACD(data []float64, fast, slow, signal int) *MACDResult {
	if fast <= 0 || slow <= 0 || signal <= 0 || fast >= slow {
		return nil
	}
	fastEMA, line := EMA(data, fast), EMA(data, slow)
	if fastEMA == nil || line == nil {
		return nil
	}
	// The slow EMA starts slow-fast bars after the fast one.
	for i := range line {
		line[i] = fastEMA[i+slow-fast] - line[i]
	}
	signalLine := EMA(line, signal)
	if signalLine == nil {
		return nil
	}
	line = line[signal-1:]
	histogram := make([]float64, len(line))
	for i := range line {
		histogram[i] = line[i] - signalLine[i]
	}
	return &MACDResult{MACD: line, Signal: signalLine, Histogram: histogram}
}

// BollingerBandsResult holds the three Bollinger Band lines.
type BollingerBandsResult struct {
	Upper  []float64
	Middle []float64 // SMA
	Lower  []float64
}

// BollingerBands computes Bollinger Bands with the given period and stddev multiplier.
// The deviation is measured around the computed average, so a flat price stays inside the bands.
// Returns nil if data is too short.
func BollingerBands(data []float64, period int, multiplier float64) *BollingerBandsResult {
	middle := SMA(data, period)
	if middle == nil {
		return nil
	}
	upper := make([]float64, len(middle))
	lower := make([]float64, len(middle))
	for i, m := range middle {
		offset := i
		var variance float64
		for j := 0; j < period; j++ {
			diff := data[offset+j] - m
			variance += diff * diff
		}
		std := math.Sqrt(variance / float64(period))
		upper[i] = m + multiplier*std
		lower[i] = m - multiplier*std
	}
	return &BollingerBandsResult{Upper: upper, Middle: middle, Lower: lower}
}

// ATR returns the Average True Range over the given period, with Wilder's smoothing.
// high, low, close must be the same length and >= period+1.
// Returns nil if inputs are too short.
func ATR(high, low, close []float64, period int) []float64 {
	if period <= 0 || len(high) != len(low) || len(high) != len(close) || len(high) <= period {
		return nil
	}
	return compute(len(close), func(last int, out []float64) (talib.OutRange, error) {
		return core.ATR(0, last, high, low, close, period, out)
	})
}

// StochasticResult holds %K and %D lines.
type StochasticResult struct {
	K []float64
	D []float64 // SMA of K
}

// Stochastic computes the Stochastic oscillator.
// kPeriod is typically 14, dPeriod is typically 3.
// Returns nil if data is too short.
func Stochastic(high, low, close []float64, kPeriod, dPeriod int) *StochasticResult {
	if kPeriod <= 0 || dPeriod <= 0 || len(high) != len(close) || len(low) != len(close) || len(close) < kPeriod {
		return nil
	}
	highest, lowest := high, low
	if kPeriod > 1 { // MAX and MIN start at a period of 2.
		highest = compute(len(high), func(last int, out []float64) (talib.OutRange, error) {
			return core.MAX(0, last, high, kPeriod, out)
		})
		lowest = compute(len(low), func(last int, out []float64) (talib.OutRange, error) {
			return core.MIN(0, last, low, kPeriod, out)
		})
	}
	k := make([]float64, len(highest))
	for i := range k {
		if highest[i] == lowest[i] {
			k[i] = 50 // midpoint when range is zero
		} else {
			k[i] = 100 * (close[i+kPeriod-1] - lowest[i]) / (highest[i] - lowest[i])
		}
	}
	return &StochasticResult{K: k, D: SMA(k, dPeriod)}
}

// ROC returns the Rate of Change as a percentage over the given period.
// roc[i] = (data[i] - data[i-period]) / data[i-period] * 100, or 0 when data[i-period] is 0.
// Returns nil if len(data) <= period or period <= 0.
func ROC(data []float64, period int) []float64 {
	if period <= 0 || len(data) <= period {
		return nil
	}
	return compute(len(data), func(last int, out []float64) (talib.OutRange, error) {
		return core.ROC(0, last, data, period, out)
	})
}

// VWAP returns the Volume-Weighted Average Price for each bar, accumulated from the first.
// typical price = (high + low + close) / 3
// VWAP[i] = cumulative(typical * volume) / cumulative(volume)
// Before the first bar with volume it is the typical price.
// All slices must be the same length >= 1.
func VWAP(high, low, close, volume []float64) []float64 {
	if len(high) != len(close) || len(low) != len(close) || len(volume) != len(close) {
		return nil
	}
	result := compute(len(close), func(last int, out []float64) (talib.OutRange, error) {
		return core.VWAP(0, last, high, low, close, volume, out)
	})
	for i := 0; i < len(result) && volume[i] == 0; i++ {
		result[i] = (high[i] + low[i] + close[i]) / 3
	}
	return result
}
