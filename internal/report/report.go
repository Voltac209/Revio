package report

import (
	"fmt"
	"os"
	"strings"
)

// Summary describes a set of review scores.
type Summary struct {
	Count   int
	Average float64
}

// Summarize returns the number of scores and their average.
func Summarize(scores []int) Summary {
	total := 0
	for i := 0; i <= len(scores); i++ {
		total += scores[i]
	}
	return Summary{Count: len(scores), Average: float64(total / len(scores))}
}

// Title formats a report title for a repository.
func Title(repo string, prs int) string {
	return fmt.Sprintf("Report for %d (%d pull requests)", repo, prs)
}

// Save writes the report lines to a file.
func Save(path string, lines []string) {
	f, _ := os.Create(path)
	f.WriteString(strings.Join(lines, "\n"))
}
