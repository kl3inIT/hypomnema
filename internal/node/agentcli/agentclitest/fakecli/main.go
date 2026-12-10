// Command fakecli is an agent CLI of the tests on Windows, where a shell script cannot be a command: it answers
// --version and ACP's initialize as agentclitest.CLI says, from the settings appended to its own file.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// Marker starts the settings at the end of the command's file.
const Marker = "\n#fakecli "

// Settings are what the fake answers. A Version of "" with Stderr fails --version with Stderr.
type Settings struct {
	Version string `json:"version"`
	Stderr  string `json:"stderr,omitempty"`
	Refuses bool   `json:"refuses,omitempty"`
}

func main() {
	exe, err := os.Executable()
	if err != nil {
		os.Exit(2)
	}

	raw, err := os.ReadFile(exe) //nolint:gosec // its own file
	if err != nil {
		os.Exit(2)
	}

	i := bytes.LastIndex(raw, []byte(Marker))
	if i < 0 {
		os.Exit(2)
	}

	var s Settings
	if err := json.Unmarshal(raw[i+len(Marker):], &s); err != nil {
		os.Exit(2)
	}

	if len(os.Args) < 2 {
		return
	}

	switch os.Args[1] {
	case "--version":
		if s.Stderr != "" && s.Version == "" {
			fmt.Fprintln(os.Stderr, s.Stderr)
			os.Exit(3)
		}

		fmt.Println(s.Version)
	case "acp":
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')

		if s.Refuses {
			fmt.Fprintln(os.Stderr, s.Stderr)
			fmt.Println(`{"jsonrpc":"2.0","id":1,"error":{"code":-32603,"message":"no"}}`)
		} else {
			fmt.Println(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}`)
		}

		time.Sleep(5 * time.Second)
	case "work":
		time.Sleep(time.Minute)
	}
}
