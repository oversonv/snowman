package cli

import apperrors "github.com/oversonv/snowman/internal/errors"

type applicationError = apperrors.AppError

func appError(code, detail string) error {
	return apperrors.New(code, detail)
}

func isApplicationError(err error, code string) bool {
	typed, ok := apperrors.As(err)
	return ok && typed.Code == code
}
