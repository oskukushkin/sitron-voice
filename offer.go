package voice

import (
	"errors"
	"strings"

	"github.com/pion/sdp/v3"
)

// On ICE-lite, only connectivity checks received from the authorized packet
// peer may establish a media destination. The browser SDP cannot assign a
// destination port, including one on the same NAT address.
func reflexiveOffer(raw string) (string, error) {
	var description sdp.SessionDescription
	if len(raw) > 24<<10 || description.UnmarshalString(raw) != nil || len(description.MediaDescriptions) != 1 {
		return "", errors.New("invalid WebRTC media offer")
	}
	audio := description.MediaDescriptions[0]
	if audio.MediaName.Media != "audio" || audio.MediaName.Port.Value <= 0 ||
		strings.Join(audio.MediaName.Protos, "/") != "UDP/TLS/RTP/SAVPF" {
		return "", errors.New("secure audio is required")
	}
	for _, attr := range audio.Attributes {
		switch attr.Key {
		case "inactive", "sendonly", "recvonly":
			return "", errors.New("two-way audio is required")
		}
	}
	if _, mux := audio.Attribute("rtcp-mux"); !mux {
		return "", errors.New("RTCP multiplexing is required")
	}
	placeholder := &sdp.ConnectionInformation{NetworkType: "IN", AddressType: "IP4",
		Address: &sdp.Address{Address: "0.0.0.0"}}
	description.ConnectionInformation = placeholder
	description.Origin.NetworkType, description.Origin.AddressType, description.Origin.UnicastAddress = "IN", "IP4", "0.0.0.0"
	audio.ConnectionInformation = placeholder
	audio.MediaName.Port.Value = 9
	description.Attributes = omitMediaDestinations(description.Attributes)
	audio.Attributes = omitMediaDestinations(audio.Attributes)
	data, err := description.Marshal()
	return string(data), err
}

func omitMediaDestinations(attrs []sdp.Attribute) []sdp.Attribute {
	filtered := attrs[:0]
	for _, attr := range attrs {
		switch attr.Key {
		case "candidate", "remote-candidates", "end-of-candidates", "rtcp":
		default:
			filtered = append(filtered, attr)
		}
	}
	return filtered
}
