package game

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
)

const bulkCommand = "IS_SPEAKING_BULK"

// madeUp are the first parts of all names (G-904).
var madeUp = []string{"Arlo", "Bine", "Caro", "Dirk", "Emmy", "Falk", "Gesa", "Hugo", "Inka", "Jost", "Kuno", "Lore"}

// bulkName carries the number of its question and its place in it, so that a
// test finds the question again (G-907).
func bulkName(r *rand.Rand, question int64, place int) string {
	return fmt.Sprintf("%s.%d.%d", madeUp[r.IntN(len(madeUp))], question, place)
}

// bulkText makes the next question of the command `bulk`.
func (g *Game) bulkText(lowest, highest int) []byte {
	g.bulks++
	n := bulkSize(g.names, lowest, highest, g.lastNames)
	fields := make([]string, 0, n+1)
	fields = append(fields, bulkCommand)
	for i := range n {
		fields = append(fields, bulkName(g.names, g.bulks, i+1))
	}
	return []byte(strings.Join(fields, "\t"))
}

// bulkSize chooses a number of names, never the last one unless there is no
// other (G-505).
func bulkSize(r *rand.Rand, lowest, highest, last int) int {
	if lowest == highest {
		return lowest
	}
	if last < lowest || last > highest {
		return lowest + r.IntN(highest-lowest+1)
	}
	n := lowest + r.IntN(highest-lowest)
	if n >= last {
		n++
	}
	return n
}

// bulkNames counts the names in a bulk question. Any other text has none.
func bulkNames(text []byte) int {
	command, names, found := bytes.Cut(text, []byte("\t"))
	if !found || string(command) != bulkCommand {
		return 0
	}
	return bytes.Count(names, []byte("\t")) + 1
}

// countItems counts the items of an answer as the game does (G-606): empty ones
// don't count.
func countItems(result string) int {
	n := 0
	for item := range strings.SplitSeq(result, "\t") {
		if item != "" {
			n++
		}
	}
	return n
}
