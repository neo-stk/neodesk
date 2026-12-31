package logging

import (
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
)

func TestRecentKeepsTheLastLines(t *testing.T) {
	defer Setup("text", "info")
	setupTo(io.Discard, "text", "info")
	for i := range recentLines + 5 {
		log.Printf("line %d", i)
	}
	log.Print("DEBUG: below the level")
	got := Recent(2)
	if len(got) != 2 || !strings.HasSuffix(got[0], fmt.Sprintf(" line %d", recentLines+3)) || !strings.HasSuffix(got[1], fmt.Sprintf(" line %d", recentLines+4)) {
		t.Errorf("the last two lines: %q", got)
	}
	if all := Recent(10 * recentLines); len(all) != recentLines || !strings.HasSuffix(all[0], " line 5") {
		t.Errorf("%d lines from %q", len(all), all[0])
	}
}
