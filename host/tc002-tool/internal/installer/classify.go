package installer

import (
	"context"
	"errors"
	"net"

	"github.com/awtrix-weather/tc002-tool/internal/installer/packages"
	"github.com/awtrix-weather/tc002-tool/internal/runlog"
)

// classifyError maps installer and package errors to typed debug-log reasons
// so the exported log never needs the raw error text.
func classifyError(err error) (runlog.Reason, bool) {
	var netErr net.Error
	switch {
	case errors.Is(err, ErrGuidedCancelled), errors.Is(err, context.Canceled):
		return runlog.ReasonCancelled, true
	case errors.Is(err, ErrConfirmationDeclined):
		return runlog.ReasonDeclined, true
	case errors.Is(err, ErrInvalidAnswer), errors.Is(err, ErrInvalidSelection):
		return runlog.ReasonInvalidSelection, true
	case errors.Is(err, packages.ErrDigestMismatch), errors.Is(err, packages.ErrMissingDigest):
		return runlog.ReasonDigestMismatch, true
	case errors.Is(err, packages.ErrDraftOrPrerelease):
		return runlog.ReasonDraftPrerelease, true
	case errors.Is(err, packages.ErrUnsupportedFormat):
		return runlog.ReasonUnsupportedFormat, true
	case errors.Is(err, packages.ErrPathEscape), errors.Is(err, packages.ErrSpecialFile),
		errors.Is(err, packages.ErrManifestMismatch), errors.Is(err, packages.ErrBoundExceeded):
		return runlog.ReasonPackageRejected, true
	case errors.Is(err, ErrSoftbootActive), errors.Is(err, ErrUnsupportedState), errors.Is(err, ErrUbootTailViolation):
		return runlog.ReasonDeviceState, true
	case errors.Is(err, ErrNotImplemented):
		return runlog.ReasonNotImplemented, true
	case errors.As(err, &netErr):
		return runlog.ReasonNetwork, true
	}
	return "", false
}

// ErrNotImplemented: the requested setup stage is not available yet.
var ErrNotImplemented = errors.New("package installation is not implemented yet")

func init() { runlog.RegisterClassifier(classifyError) }
