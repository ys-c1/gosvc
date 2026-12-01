// Command drainlive 只跑真实回环套接字的停机顺序证据并写 live-ordering.json。
//
//	go run ./cmd/drainlive [--out artifacts/drainlab]
package main

import (
	"flag"
	"fmt"
	"os"

	"gosvc/internal/shutdown"
)

func main() {
	out := flag.String("out", "artifacts/drainlab", "产物输出目录")
	flag.Parse()

	proof, err := shutdown.RunLiveProof()
	if err != nil {
		fmt.Fprintln(os.Stderr, "live proof failed:", err)
		os.Exit(1)
	}
	if err := shutdown.WriteLiveProof(*out, proof); err != nil {
		fmt.Fprintln(os.Stderr, "write evidence failed:", err)
		os.Exit(1)
	}
	for _, sc := range proof.Scenarios {
		fmt.Printf("%s pass=%v admitted_after_announce=%v got_200=%v drained=%v remaining=%d err=%q\n",
			sc.ID, sc.Pass, sc.AdmittedAfterAnnounce,
			sc.ClientGotResponse && sc.ClientStatusCode == 200,
			sc.Drained, sc.TrackedRemainingAtDeadline, sc.ClientError)
		for _, c := range sc.Checks {
			fmt.Printf("   [%v] %s %s\n", c.Pass, c.ID, c.Detail)
		}
	}
	fmt.Printf("all_passed=%v -> %s/live-ordering.json\n", proof.AllPassed, *out)
	if !proof.AllPassed {
		os.Exit(2)
	}
}
