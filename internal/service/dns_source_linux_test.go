package service

import "testing"

// Linux assigns the complete 127.0.0.0/8 range to loopback and prefers 127.0.0.1 as the reply source.
func TestUDPReplyLeavesFromTheQueriedAddress(t *testing.T) {
	for _, bind := range []string{"0.0.0.0:0", "[::]:0"} {
		checkUDPReply(t, bind, "127.0.0.2")
	}
}
