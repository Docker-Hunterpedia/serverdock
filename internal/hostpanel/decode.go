package hostpanel

import (
	"encoding/json"

	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob" // one vocabulary, split only by what it links
)

// decodeAnswer reads the data of a read by the decoder of its kind (plan 0062 D6). The reads
// that only root of the panel's own server answers are taken as they are.
func decodeAnswer(b []byte, into any) (err error) {
	switch p := into.(type) {
	case *ServicesData:
		*p, err = DecodeServices(b)
	case *JournalData:
		*p, err = DecodeJournal(b, WideOutput, MaxOwnAnswer)
	case *Settings:
		*p, err = DecodeSettings(b)
	default:
		err = json.Unmarshal(b, into)
	}
	return err
}
