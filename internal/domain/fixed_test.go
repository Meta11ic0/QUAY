package domain

import "testing"

func TestParseFixedValid(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"0", 0},
		{"100", 100_000_000_00},
		{"100.0", 100_000_000_00},
		{"100.5", 100_500_000_00},
		{"0.5", 50_000_000},
		{"100.00000000", 100_000_000_00},
		{"0.00000001", 1},
		{"10.00000000", 1_000_000_000},
		{"92233720368.54775807", 9_223_372_036_854_775_807}, // int64 定点上限
		{"-1.5", -150_000_000},
	}
	for _, c := range cases {
		got, err := ParseFixed(c.in)
		if err != nil {
			t.Errorf("ParseFixed(%q) 意外报错: %v", c.in, err)
			continue
		}
		if int64(got) != c.want {
			t.Errorf("ParseFixed(%q) = %d, want %d", c.in, int64(got), c.want)
		}
	}
}

func TestParseFixedInvalid(t *testing.T) {
	cases := []string{
		"", ".", ".5", "5.", "+5", "00.5", "01", "-01",
		"1e8", "1E8", " 5", "5 ", "1,000", "abc", "1.2.3", "-", "--1",
		"0.123456789", "0.000000001",
		"92233720369", // 溢出 int64 定点上限
		"92233720368.999999999",
	}
	for _, c := range cases {
		if got, err := ParseFixed(c); err == nil {
			t.Errorf("ParseFixed(%q) = %d, want error", c, int64(got))
		}
	}
}

func TestFixedString(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{0, "0.00000000"},
		{1, "0.00000001"},
		{100_000_000_00, "100.00000000"},
		{100_500_000_00, "100.50000000"},
		{-150_000_000, "-1.50000000"},
	}
	for _, c := range cases {
		if got := Fixed(c.in).String(); got != c.want {
			t.Errorf("Fixed(%d).String() = %q, want %q", c.in, got, c.want)
		}
	}
}
