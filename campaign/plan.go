package campaign

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// newBatch is a batch with every default filled in.
func newBatch(target string) core.Batch {
	settings := core.Defaults()
	if target == "fake" {
		settings = core.Quick()
	}
	return core.Batch{Target: target, Setup: "default", Crash: core.Failover, Count: 1, Settings: settings}
}

// readPlan reads a plan file: "batches", a list of core.Batch in JSON. Whatever it
// leaves out gets the default.
func readPlan(path string) ([]core.Batch, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		// As with --config, somebody may have put the JSON where the name goes.
		var file *fs.PathError
		if errors.As(err, &file) {
			err = file.Err
		}
		return nil, fmt.Errorf("reading the plan: %w", err)
	}
	var plan struct {
		Batches []json.RawMessage `json:"batches"`
	}
	if err := strictJSON(data, &plan); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(plan.Batches) == 0 {
		return nil, fmt.Errorf("%s has no batches in it", path)
	}
	batches := make([]core.Batch, len(plan.Batches))
	for i, raw := range plan.Batches {
		// The target says which defaults to start from, so it's read first. Reading
		// the whole batch over them then only changes what's in the file.
		var first struct{ Target string }
		if err := json.Unmarshal(raw, &first); err != nil {
			return nil, fmt.Errorf("%s: batch %d: %w", path, i+1, err)
		}
		if first.Target == "" {
			first.Target = "fake"
		}
		batches[i] = newBatch(first.Target)
		if err := strictJSON(raw, &batches[i]); err != nil {
			return nil, fmt.Errorf("%s: batch %d: %w", path, i+1, err)
		}
	}
	return batches, nil
}

// strictJSON refuses a field it doesn't know. A misspelled "count" would
// otherwise quietly mean one crash, and a misspelled "tls" that it's off.
func strictJSON(data []byte, to any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(to); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there's more after the end of the JSON")
	}
	return nil
}
