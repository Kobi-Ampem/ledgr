// Command ledgr runs the payments ledger API and its admin tasks.
package main

import (
	"fmt"
	"os"
)

const usage = `usage: ledgr <command> [flags]

commands:
  serve          run the HTTP API and the webhook dispatcher
  migrate        apply database migrations
  create-client  create an API client and print its key once
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	default:
		fmt.Fprintf(os.Stderr, "ledgr: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}
