package campaign

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// drivers are the modules that talk to the databases under test, by the name
// that goes in the results.
var drivers = map[string]string{
	"github.com/jackc/pgx/v5":        "pgx",
	"github.com/go-sql-driver/mysql": "go-sql-driver/mysql",
	"github.com/redis/go-redis/v9":   "go-redis",
	"go.mongodb.org/mongo-driver/v2": "mongo-go-driver",
}

// surroundings is what a run needs to know about where it runs: what to write
// down about this machine, and how to check its own network.
func (p Parts) surroundings(ctx context.Context, cfg core.Config) (map[string]string, func(context.Context) error, error) {
	build, _ := debug.ReadBuildInfo() // nil if there's none, which only loses the driver versions
	info, err := clientInfo(ctx, build, cfg.Region != "", p.metadata)
	return info, networkCheck(cfg.Region, p.dial), err
}

// clientInfo says where the tool ran, which someone needs to repeat a test. AWS
// only allows publishing a benchmark together with that. On AWS it asks the
// server's metadata service what kind of server this is.
func clientInfo(ctx context.Context, build *debug.BuildInfo, onAWS bool, metadata *imds.Client) (map[string]string, error) {
	info := map[string]string{"os": runtime.GOOS + "/" + runtime.GOARCH, "go": runtime.Version()}
	// Linux says which distribution and version it is in this file.
	release, _ := os.ReadFile("/etc/os-release")
	for line := range strings.Lines(string(release)) {
		if name, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			info["os"] = strings.Trim(name, "\"\n") + ", " + info["os"]
		}
	}
	if build != nil {
		for _, dep := range build.Deps {
			if name := drivers[dep.Path]; name != "" {
				info[name] = dep.Version
			}
		}
	}
	if !onAWS {
		return info, nil
	}

	if metadata == nil {
		metadata = imds.New(imds.Options{})
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for name, path := range map[string]string{
		"server type": "instance-type",
		"zone":        "placement/availability-zone",
		"image":       "ami-id",
	} {
		value, err := ask(ctx, metadata, path)
		if err != nil {
			return nil, fmt.Errorf("asking which server this is, which results on AWS have to say: %w", err)
		}
		info[name] = value
	}
	return info, nil
}

func ask(ctx context.Context, metadata *imds.Client, path string) (string, error) {
	out, err := metadata.GetMetadata(ctx, &imds.GetMetadataInput{Path: path})
	if err != nil {
		return "", err
	}
	defer out.Content.Close()
	b, err := io.ReadAll(out.Content)
	return string(b), err
}
