package errs

import (
	"errors"

	pkgerr "github.com/pkg/errors"
)

var (
	ObjectNotFound          = errors.New("object not found")
	ObjectAlreadyExists     = errors.New("object already exists")
	NotFolder               = errors.New("not a folder")
	NotFile                 = errors.New("not a file")
	IgnoredSystemFile       = errors.New("system file upload ignored")
	ResumableOffsetMismatch = errors.New("resumable upload offset mismatch")
	ResumableInProgress     = errors.New("resumable upload already in progress")
)

func IsObjectNotFound(err error) bool {
	return errors.Is(pkgerr.Cause(err), ObjectNotFound)
}

func IsObjectAlreadyExists(err error) bool {
	return errors.Is(pkgerr.Cause(err), ObjectAlreadyExists)
}
