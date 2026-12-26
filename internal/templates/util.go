package templates

import (
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func marshal(in any) ([]byte, error) { return json.Marshal(in) }

// userText is what an error may say to the person.
func userText(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	var de *actions.DeniedError
	if errors.As(err, &de) {
		return de.Reason
	}
	// A refusal of an input, which the registry has redacted already.
	if errors.Is(err, actions.ErrInvalidInput) {
		return err.Error()
	}
	return "an internal error; see the server log"
}
