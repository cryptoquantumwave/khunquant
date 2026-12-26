package ta_test

import (
	"math"
	"testing"

	"github.com/cryptoquantumwave/khunquant/pkg/ta"
)

// The expected values below are worked out by hand.

func checkValues(t *testing.T, name string, got, want []float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
	for i := range want {
		if !almostEqual(got[i], want[i], 1e-9) {
			t.Errorf("%s[%d] = %v, want %v", name, i, got[i], want[i])
		}
	}
}

func TestEMA_Values(t *testing.T) {
	checkValues(t, "EMA", ta.EMA([]float64{1, 2, 4, 8}, 2), []float64{3.0 / 2, 19.0 / 6, 115.0 / 18})
}

func TestRSI_Values(t *testing.T) {
	// Gains and losses average to 0.5 and 0.5, then to 1.25 and 0.25.
	checkValues(t, "RSI", ta.RSI([]float64{10, 11, 10, 12}, 2), []float64{50, 250.0 / 3})
}

func TestMACD_Values(t *testing.T) {
	m := ta.MACD([]float64{1, 2, 4, 8}, 1, 2, 2)
	if m == nil {
		t.Fatal("expected non-nil MACD")
	}
	checkValues(t, "MACD", m.MACD, []float64{5.0 / 6, 29.0 / 18})
	checkValues(t, "Signal", m.Signal, []float64{2.0 / 3, 35.0 / 27})
	checkValues(t, "Histogram", m.Histogram, []float64{1.0 / 6, 17.0 / 54})
}

func TestBollingerBands_Values(t *testing.T) {
	bb := ta.BollingerBands([]float64{2, 4, 8}, 2, 3)
	if bb == nil {
		t.Fatal("expected non-nil BollingerBands")
	}
	checkValues(t, "Upper", bb.Upper, []float64{6, 12})
	checkValues(t, "Middle", bb.Middle, []float64{3, 6})
	checkValues(t, "Lower", bb.Lower, []float64{0, 0})
}

func TestBollingerBands_FlatPriceIsInsideTheBands(t *testing.T) {
	// The average of equal prices can be off in the last digit. The price must not
	// end up outside the bands: a plan may buy on close < lower.
	for _, price := range []float64{0.1, 0.9998, 30.01, 34.37} {
		data := make([]float64, 200)
		for i := range data {
			data[i] = price
		}
		bb := ta.BollingerBands(data, 20, 2)
		if bb == nil {
			t.Fatal("expected non-nil BollingerBands")
		}
		for i := range bb.Middle {
			if price < bb.Lower[i] || price > bb.Upper[i] {
				t.Fatalf("price %v is outside the bands %v, %v at %d", price, bb.Lower[i], bb.Upper[i], i)
			}
		}
	}
}

func TestInvalidPeriods(t *testing.T) {
	data := make([]float64, 60)
	for i := range data {
		data[i] = float64(i + 1)
	}
	for _, p := range []int{math.MinInt32, -1, 0, 61} {
		if ta.SMA(data, p) != nil || ta.EMA(data, p) != nil || ta.RSI(data, p) != nil || ta.ROC(data, p) != nil ||
			ta.ATR(data, data, data, p) != nil || ta.BollingerBands(data, p, 2) != nil || ta.Stochastic(data, data, data, p, 3) != nil {
			t.Errorf("period %d: want nil from every indicator", p)
		}
		if ta.MACD(data, 12, 26, p) != nil || ta.MACD(data, p, 26, 9) != nil {
			t.Errorf("period %d: want nil from MACD", p)
		}
	}
	if ta.ATR(data, data[1:], data, 14) != nil || ta.ATR(data[1:], data, data, 14) != nil {
		t.Error("ATR of slices of different lengths should return nil")
	}
}

func TestATR_WilderSmoothing(t *testing.T) {
	high := []float64{10, 11, 14, 12, 13}
	low := []float64{9, 9, 10, 11, 7}
	closes := []float64{9.5, 10, 11, 12, 8}
	// True ranges 2, 4, 1, 6: the first two average to 3, then ATR = (ATR + TR) / 2.
	checkValues(t, "ATR", ta.ATR(high, low, closes, 2), []float64{3, 2, 4})
}

func TestStochastic_Values(t *testing.T) {
	high := []float64{10, 20, 30, 25, 25, 25}
	low := []float64{0, 10, 10, 25, 25, 25}
	closes := []float64{5, 20, 12, 25, 25, 25}
	s := ta.Stochastic(high, low, closes, 3, 2)
	if s == nil {
		t.Fatal("expected non-nil Stochastic")
	}
	// The last window has no range: %K is 50.
	checkValues(t, "K", s.K, []float64{40, 75, 75, 50})
	checkValues(t, "D", s.D, []float64{57.5, 75, 62.5})

	s = ta.Stochastic(high, low, closes, 1, 1)
	if s == nil {
		t.Fatal("expected non-nil Stochastic for kPeriod 1")
	}
	checkValues(t, "K(1)", s.K, []float64{50, 100, 10, 50, 50, 50})
}

func TestVWAP_Values(t *testing.T) {
	high := []float64{11, 21, 41}
	low := []float64{9, 19, 39}
	closes := []float64{10, 20, 40}
	// The first bar has no volume: VWAP is its typical price.
	checkValues(t, "VWAP", ta.VWAP(high, low, closes, []float64{0, 1, 3}), []float64{10, 20, 35})
}
