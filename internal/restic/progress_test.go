package restic

import (
	"encoding/json"
	"testing"
)

func TestProgressReadsErrorCount(t *testing.T) {
	var p Progress
	line := `{"message_type":"status","percent_done":0.5,"files_done":3,"total_files":6,"bytes_done":10,"total_bytes":20,"error_count":2,"current_files":["/a"]}`
	if err := json.Unmarshal([]byte(line), &p); err != nil {
		t.Fatal(err)
	}
	if p.ErrorCount != 2 || p.FilesDone != 3 || p.BytesDone != 10 || len(p.CurrentFiles) != 1 {
		t.Fatalf("progress = %+v", p)
	}
}
