package quality

import (
	"encoding/json"
	"os"
)

func save(path string, data []byte, value any) error {
	// ruleid: ignored-json-decode
	_ = json.Unmarshal(data, &value)
	// ruleid: ignored-json-encode
	body, _ := json.Marshal(value)
	// ruleid: ignored-file-write
	_ = os.WriteFile(path, body, 0600)

	// ok: ignored-json-decode
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	// ok: ignored-json-encode
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	// ok: ignored-file-write
	return os.WriteFile(path, body, 0600)
}
