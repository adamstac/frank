package inspection

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type v1Keys map[string]v1Keys

var (
	sourceKeys     = v1Keys{"file": nil, "line": nil}
	routeKeys      = v1Keys{"method": nil, "pattern": nil, "name": nil, "source": sourceKeys, "order": nil}
	diagnosticKeys = v1Keys{"code": nil, "message": nil, "source": sourceKeys, "order": nil}
	envelopeKeys   = v1Keys{"schema": nil, "framework": nil, "routes": routeKeys, "diagnostics": diagnosticKeys}
)

func checkKeys(document []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(document))

	decoder.UseNumber()
	return checkValueKeys(decoder, envelopeKeys)
}

func checkValueKeys(decoder *json.Decoder, known v1Keys) error {
	start, err := decoder.Token()
	if err != nil {
		return unreadableKeys(err)
	}
	if _, composite := start.(json.Delim); !composite {
		return nil
	}
	seen := map[string]bool{}
	for decoder.More() {
		inner := known
		if start == json.Delim('{') {
			token, err := decoder.Token()
			if err != nil {
				return unreadableKeys(err)
			}
			key, _ := token.(string)
			if seen[key] {
				return malformed(fmt.Sprintf("an object repeats the key %q%s", key, envelopeAdvice))
			}
			seen[key] = true
			var exact bool
			if inner, exact = known[key]; !exact {
				for name := range known {
					if strings.EqualFold(name, key) {
						return malformed(fmt.Sprintf("the key %q must be written as %q%s", key, name, envelopeAdvice))
					}
				}
			}
		}
		if err := checkValueKeys(decoder, inner); err != nil {
			return err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return unreadableKeys(err)
	}
	return nil
}

func unreadableKeys(err error) error {
	return &ProtocolError{Code: CodeMalformedEnvelope, Message: "invalid inspection envelope" + outputAdvice, cause: fmt.Errorf("read envelope keys: %w", err)}
}
