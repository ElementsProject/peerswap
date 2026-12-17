package swap

import (
	"bytes"
	"fmt"
	"os"
	"sort"
)

// writeMermaidFile writes the state machine as a mermaid diagram.
//
// The generated files are checked in, so states and their events are written in
// sorted order: with map iteration order every run produced a different file for
// an unchanged state machine.
func writeMermaidFile(filename string, states States) error {
	f, err := os.Create(filename)
	if err != nil {
		return err
	}
	defer f.Close()

	var b bytes.Buffer
	fmt.Fprint(&b, "```mermaid\nstateDiagram-v2\n")

	stateNames := make([]string, 0, len(states))
	for state := range states {
		stateNames = append(stateNames, string(state))
	}
	sort.Strings(stateNames)

	for _, stateName := range stateNames {
		state := StateType(stateName)
		if len(state) > 0 {
			fmt.Fprintf(&b, "%s\n", state)
		} else {
			state = "[*]"
		}

		edges := states[StateType(stateName)].Events
		eventNames := make([]string, 0, len(edges))
		for event := range edges {
			eventNames = append(eventNames, string(event))
		}
		sort.Strings(eventNames)

		for _, eventName := range eventNames {
			event := EventType(eventName)
			fmt.Fprintf(&b, "%s --> %s: %s\n", state, edges[event], event)
		}
	}
	fmt.Fprint(&b, "```")

	_, err = f.Write(b.Bytes())
	return err
}

func SwapInSenderStatesToMermaid(filename string) error {
	return writeMermaidFile(filename, getSwapInSenderStates())
}

func SwapInReceiverStatesToMermaid(filename string) error {
	return writeMermaidFile(filename, getSwapInReceiverStates())
}

func SwapOutSenderStatesToMermaid(filename string) error {
	return writeMermaidFile(filename, getSwapOutSenderStates())
}
func SwapOutReceiverStatesToMermaid(filename string) error {
	return writeMermaidFile(filename, getSwapOutReceiverStates())
}
