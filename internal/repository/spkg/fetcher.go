package spkg

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// FetchChannelStatus verifies the signed SPKG channel index and returns its status summary.
func FetchChannelStatus(ctx context.Context, channel domain.Channel) (domain.ChannelStatus, error) {
	started := time.Now()
	index, err := LoadSnowpkgIndex(ctx, channel)
	if err != nil {
		return domain.ChannelStatus{}, err
	}
	count := 0
	for _, versions := range index.Packages {
		count += len(versions)
	}
	base, _ := url.Parse(strings.TrimRight(channel.URL, "/") + "/index.json")
	return domain.ChannelStatus{Status: 200, Reason: "OK", FinalURL: base.String(), ContentType: "application/json", PackageCount: count, ElapsedMS: time.Since(started).Milliseconds()}, nil
}
