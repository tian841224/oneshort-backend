package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"reflect"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// Request structs declare their rules with `binding:"..."` tags (go-playground/validator)
// next to the json, form or uri tag that names the field. Validation errors report that
// name, so they match api/openapi.yaml.
func init() {
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterTagNameFunc(fieldName)
	}
}

func fieldName(f reflect.StructField) string {
	for _, tag := range []string{"json", "form", "uri"} {
		name, _, _ := strings.Cut(f.Tag.Get(tag), ",")
		if name == "-" {
			return ""
		}
		if name != "" {
			return name
		}
	}
	return f.Name
}

// BindJSON decodes and validates an application/json body into dst.
func BindJSON(c *gin.Context, dst any) error {
	mt, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mt != "application/json" {
		return apperr.ErrValidation.WithFields(apperr.FieldError{
			Field: "Content-Type", Code: apperr.CodeRequestValidationFailed, Message: "must be application/json",
		})
	}
	if err := c.ShouldBindWith(dst, binding.JSON); err != nil {
		return bindError(err, "body")
	}
	return nil
}

// BindQuery decodes and validates query parameters (`form` tags) into dst.
func BindQuery(c *gin.Context, dst any) error {
	if err := c.ShouldBindQuery(dst); err != nil {
		return bindError(err, "query")
	}
	return nil
}

// BindURI decodes and validates path parameters (`uri` tags) into dst.
func BindURI(c *gin.Context, dst any) error {
	if err := c.ShouldBindUri(dst); err != nil {
		return bindError(err, "path")
	}
	return nil
}

// bindError turns decoding and validation errors into REQUEST_VALIDATION_FAILED with
// field details. Field messages are technical (English); clients rely on codes.
func bindError(err error, where string) error {
	if IsBodyTooLarge(err) {
		return apperr.ErrBodyTooLarge
	}
	var fields []apperr.FieldError
	var ves validator.ValidationErrors
	var ute *json.UnmarshalTypeError
	switch {
	case errors.As(err, &ves):
		for _, fe := range ves {
			fields = append(fields, apperr.FieldError{
				Field:   fieldPath(fe.Namespace()),
				Code:    apperr.CodeRequestValidationFailed,
				Message: rule(fe),
			})
		}
	case errors.As(err, &ute):
		field := ute.Field
		if field == "" {
			field = where
		}
		fields = append(fields, apperr.FieldError{
			Field: field, Code: apperr.CodeRequestValidationFailed, Message: "must be " + ute.Type.String(),
		})
	default:
		fields = append(fields, apperr.FieldError{Field: where, Code: apperr.CodeRequestValidationFailed, Message: err.Error()})
	}
	return apperr.ErrValidation.WithCause(err).WithFields(fields...)
}

// fieldPath drops the struct type name: "CreatePartyRequest.slots[0].role" → "slots[0].role".
func fieldPath(ns string) string {
	if _, rest, ok := strings.Cut(ns, "."); ok {
		return rest
	}
	return ns
}

func rule(fe validator.FieldError) string {
	if fe.Param() == "" {
		return "failed " + fe.Tag()
	}
	return fmt.Sprintf("failed %s=%s", fe.Tag(), fe.Param())
}
