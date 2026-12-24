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
	return "an internal error; see the server log"
}
