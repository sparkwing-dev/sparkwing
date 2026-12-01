package client

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/sparkwing-dev/sparkwing/internal/wingd"
)

const maxProfileBytes = 64 << 20

// safety: the client waits past the capture window for connection setup and profile encoding.
const profileGrace = 30 * time.Second

func profileDeadline(seconds int) time.Duration {
	return time.Duration(seconds)*time.Second + profileGrace
}

// ProfileLocalController captures one profile of the running local controller
// for home without starting a process. seconds is the capture window for timed
// types and zero for snapshots. It returns ErrNoDaemon when none is running.
func ProfileLocalController(ctx context.Context, home, kind string, seconds int) ([]byte, error) {
	if seconds < 0 || seconds > wingd.DaemonProfileMaxSeconds {
		return nil, fmt.Errorf("wingd/client: profile window must be 0 to %d seconds", wingd.DaemonProfileMaxSeconds)
	}
	sock, err := wingd.SocketPath(home)
	if err != nil {
		return nil, err
	}
	query := url.Values{"type": {kind}}
	if seconds > 0 {
		query.Set("seconds", strconv.Itoa(seconds))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, APIBaseURL+controllerPath+"profile?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	data, err := apiExchange(newAPIClient(wingd.APISocketBeside(sock), profileDeadline(seconds)), request, maxProfileBytes)
	if dialMeansAbsent(err) {
		return nil, ErrNoDaemon
	}
	return data, err
}
