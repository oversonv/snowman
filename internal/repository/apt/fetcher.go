package apt

import (
	"context"
	"net/url"
	"strings"
	"time"

	"github.com/oversonv/snowman/internal/domain"
)

// FetchChannelStatus probes a channel's APT repository and returns its status summary.
func FetchChannelStatus(ctx context.Context, channel domain.Channel) (domain.ChannelStatus, error) {
	started := time.Now()
	channel = domain.DefaultChannel(channel)
	index, err := LoadAPTIndex(ctx, channel)
	if err != nil {
		return domain.ChannelStatus{}, err
	}
	count := 0
	for _, versions := range index.Packages {
		count += len(versions)
	}
	base := strings.TrimRight(channel.URL, "/") + "/"
	parsed, _ := url.Parse(base + "dists/" + channel.Distribution + "/Release")
	return domain.ChannelStatus{
		Status:       200,
		Reason:       "OK",
		FinalURL:     parsed.String(),
		ContentType:  "application/vnd.debian.apt-repository",
		PackageCount: count,
		ElapsedMS:    time.Since(started).Milliseconds(),
	}, nil
}
