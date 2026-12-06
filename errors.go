package snowman

import apperrors "github.com/oversonv/snowman/internal/errors"

type applicationError = apperrors.AppError

func appError(code, detail string) error {
	return apperrors.New(code, detail)
}

func wrapAppError(code, operation string, cause error) error {
	return apperrors.Wrap(code, operation, cause)
}

func isApplicationError(err error, code string) bool {
	typed, ok := apperrors.As(err)
	return ok && typed.Code == code
}
