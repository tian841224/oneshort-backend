// 用途：把 HTTP 請求的內容（JSON body、query 參數、路徑參數）解析進 Go struct 並驗證。
// 驗證失敗時統一轉成 REQUEST_VALIDATION_FAILED 錯誤，並列出哪個欄位有問題。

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

// request struct 用 `binding:"..."` tag（go-playground/validator）宣告驗證規則，
// 寫在 json、form 或 uri tag 旁邊。驗證錯誤會回報這些 tag 的欄位名稱，
// 所以會和 api/openapi.yaml 的欄位名一致。
func init() {
	if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
		v.RegisterTagNameFunc(fieldName)
	}
}

// fieldName 依序取 json、form、uri tag 當作欄位名稱；都沒有就用 Go 欄位名。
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

// BindJSON 解析並驗證 application/json 的 body，放進 dst。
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

// BindQuery 解析並驗證 query 參數（用 `form` tag），放進 dst。
func BindQuery(c *gin.Context, dst any) error {
	if err := c.ShouldBindQuery(dst); err != nil {
		return bindError(err, "query")
	}
	return nil
}

// BindURI 解析並驗證路徑參數（用 `uri` tag），放進 dst。
func BindURI(c *gin.Context, dst any) error {
	if err := c.ShouldBindUri(dst); err != nil {
		return bindError(err, "path")
	}
	return nil
}

// bindError 把解析與驗證錯誤轉成帶有欄位細節的 REQUEST_VALIDATION_FAILED。
// 欄位訊息是英文技術說明，前端只依錯誤碼判斷、不直接顯示。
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

// fieldPath 去掉 struct 型別名稱："CreatePartyRequest.slots[0].role" → "slots[0].role"。
func fieldPath(ns string) string {
	if _, rest, ok := strings.Cut(ns, "."); ok {
		return rest
	}
	return ns
}

// rule 把驗證失敗的規則寫成像 "failed max=20" 的簡短說明。
func rule(fe validator.FieldError) string {
	if fe.Param() == "" {
		return "failed " + fe.Tag()
	}
	return fmt.Sprintf("failed %s=%s", fe.Tag(), fe.Param())
}
