package types

import "errors"

// ErrPermanent marks a send that fails because of the message itself (too
// large, not encodable): sending it again fails the same way. Providers wrap
// it; every other send error is worth a retry.
var ErrPermanent = errors.New("msq: message can never be published")
