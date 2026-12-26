package owner

import (
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

// maxFaultLines limits the log for each second, because an anonymous client can repeat a request that fails.
const maxFaultLines = 10

var (
	faultLog    = log.New(os.Stderr, "", log.LstdFlags|log.LUTC)
	faultBudget struct {
		sync.Mutex
		second int64
		lines  int
	}
)

// LogFault records the cause of a server fault under the request identifier of its response.
// The response itself contains no cause. Do not pass an error that contains a secret.
func LogFault(w http.ResponseWriter, err error) {
	faultBudget.Lock()
	defer faultBudget.Unlock()
	if now := time.Now().Unix(); now != faultBudget.second {
		faultBudget.second, faultBudget.lines = now, 0
	}
	if faultBudget.lines >= maxFaultLines {
		return
	}
	faultBudget.lines++
	faultLog.Printf("request_id=%s error=%q", w.Header().Get("X-Request-ID"), err)
}
