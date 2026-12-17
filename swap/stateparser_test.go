package swap

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The generated mermaid files are checked in, so the writer has to produce them
// in a stable order. With map iteration order, regenerating the diagrams for an
// unchanged state machine rewrote every line of the file.
func TestWriteMermaidFileWritesStatesAndEventsInOrder(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "swap-out-receiver-states.md")
	require.NoError(t, writeMermaidFile(filename, getSwapOutReceiverStates()))

	content, err := os.ReadFile(filename)
	require.NoError(t, err)

	lines := strings.Split(string(content), "\n")
	require.Contains(t, lines, "stateDiagram-v2")

	var states []string
	eventsByState := map[string][]string{}
	current := ""
	for _, line := range lines {
		if line == "" || strings.HasPrefix(line, "```") || line == "stateDiagram-v2" {
			continue
		}
		edge := strings.SplitN(line, " --> ", 2)
		if len(edge) == 1 {
			current = line
			states = append(states, line)
			continue
		}
		event := strings.SplitN(edge[1], ": ", 2)
		require.Len(t, event, 2, "unexpected edge line %q", line)
		eventsByState[current] = append(eventsByState[current], event[1])
	}

	require.NotEmpty(t, states, "no states were written to the diagram")
	assert.True(t, sort.StringsAreSorted(states), "states are not in order: %v", states)

	for state, events := range eventsByState {
		assert.True(t, sort.StringsAreSorted(events), "events of %q are not in order: %v", state, events)
	}
}
