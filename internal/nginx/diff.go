package nginx

import "strings"

// DiffLine — строка сравнения: Op " " без изменений, "-" удалена, "+" добавлена, "@" пропуск.
type DiffLine struct {
	Op   string `json:"op"`
	Text string `json:"text"`
}

const diffContext = 3

func lines(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// Diff сравнивает тексты построчно и оставляет только изменения с окружением.
func Diff(a, b string) []DiffLine {
	x, y := lines(a), lines(b)
	// общие начало и конец не участвуют в таблице LCS
	pre := 0
	for pre < len(x) && pre < len(y) && x[pre] == y[pre] {
		pre++
	}
	suf := 0
	for suf < len(x)-pre && suf < len(y)-pre && x[len(x)-1-suf] == y[len(y)-1-suf] {
		suf++
	}
	mx, my := x[pre:len(x)-suf], y[pre:len(y)-suf]
	var all []DiffLine
	for _, l := range x[:pre] {
		all = append(all, DiffLine{" ", l})
	}
	if len(mx)*len(my) > 4_000_000 { // слишком большая разница: целиком «было/стало»
		for _, l := range mx {
			all = append(all, DiffLine{"-", l})
		}
		for _, l := range my {
			all = append(all, DiffLine{"+", l})
		}
	} else {
		n, m := len(mx), len(my)
		t := make([][]int32, n+1)
		for i := range t {
			t[i] = make([]int32, m+1)
		}
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if mx[i] == my[j] {
					t[i][j] = t[i+1][j+1] + 1
				} else {
					t[i][j] = max(t[i+1][j], t[i][j+1])
				}
			}
		}
		for i, j := 0, 0; i < n || j < m; {
			switch {
			case i < n && j < m && mx[i] == my[j]:
				all = append(all, DiffLine{" ", mx[i]})
				i, j = i+1, j+1
			case i < n && (j == m || t[i+1][j] >= t[i][j+1]):
				all = append(all, DiffLine{"-", mx[i]})
				i++
			default:
				all = append(all, DiffLine{"+", my[j]})
				j++
			}
		}
	}
	for _, l := range x[len(x)-suf:] {
		all = append(all, DiffLine{" ", l})
	}
	keep := make([]bool, len(all))
	for i, l := range all {
		if l.Op != " " {
			for k := max(0, i-diffContext); k <= min(len(all)-1, i+diffContext); k++ {
				keep[k] = true
			}
		}
	}
	var out []DiffLine
	skipped := false
	for i, l := range all {
		if keep[i] {
			if skipped {
				out = append(out, DiffLine{"@", "…"})
				skipped = false
			}
			out = append(out, l)
		} else {
			skipped = true
		}
	}
	return out
}
