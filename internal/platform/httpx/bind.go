// 用途：把 HTTP 請求的內容（JSON body、query 參數、路徑參數）解析進 Go struct 並驗證。
// 驗證失敗時統一轉成 REQUEST_VALIDATION_FAILED 錯誤，僅在可安全辨識時提供欄位資訊。

package httpx

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"reflect"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

// request struct 用 `binding:"..."` tag（go-playground/validator）宣告驗證規則，
// 寫在 json、form 或 uri tag 旁邊。驗證錯誤會回報這些 tag 的欄位名稱，
// 與實際請求 JSON／query／path 欄位名一致。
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

func requireJSON(c *gin.Context) error {
	mt, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mt != "application/json" {
		return apperr.ErrValidation.WithFields(apperr.FieldError{
			Field: "Content-Type", Code: apperr.CodeRequestValidationFailed, Message: "必須為 application/json",
		})
	}
	return nil
}

// BindJSON 解析並驗證 application/json 的 body，放進 dst。
func BindJSON(c *gin.Context, dst any) error {
	recordBinding(c, bindBody, dst)
	if err := requireJSON(c); err != nil {
		return err
	}
	if err := c.ShouldBindWith(dst, binding.JSON); err != nil {
		return bindError(err, "body")
	}
	return nil
}

// BindStrictJSON 驗證完整的單一 JSON 值，精確比對欄位名，拒絕重複鍵和無效 Unicode。
func BindStrictJSON(c *gin.Context, dst any) error {
	recordBinding(c, bindBody, dst)
	return bindSingleJSON(c, dst, true)
}

// BindWebhookJSON 允許外部服務新增未知欄位，仍拒絕重複鍵、無效 Unicode 和多份 JSON。
// 驗證失敗時省略外部欄位與原始解碼錯誤，避免回顯或記錄未受信任的內容。
func BindWebhookJSON(c *gin.Context, dst any) error {
	err := bindSingleJSON(c, dst, false)
	if errors.Is(err, apperr.ErrValidation) {
		return apperr.ErrValidation
	}
	return err
}

func bindSingleJSON(c *gin.Context, dst any, rejectUnknown bool) error {
	if err := requireJSON(c); err != nil {
		return err
	}
	if err := jsonv2.UnmarshalRead(c.Request.Body, dst, jsonv2.RejectUnknownMembers(rejectUnknown)); err != nil {
		field := "body"
		var sem *jsonv2.SemanticError
		// 未知鍵來自任意輸入，只對已知欄位的值錯誤回傳欄位名。
		if errors.As(err, &sem) && !errors.Is(err, jsonv2.ErrUnknownName) && sem.JSONPointer != "" && sem.JSONPointer.Parent() == "" {
			field = sem.JSONPointer.LastToken()
		}
		return bindError(err, field)
	}
	// 讓所有欄位都可省略的請求也能區分 {} 與 null，避免驗證器解參照空指標。
	if v := reflect.ValueOf(dst).Elem(); v.Kind() == reflect.Pointer && v.IsNil() {
		return apperr.ErrValidation
	}
	if err := binding.Validator.ValidateStruct(dst); err != nil {
		return bindError(err, "body")
	}
	return nil
}

// DecodeJSONItem 逐筆解碼時保留陣列索引。物件沿用 binding 標記，純量的驗證規則由 rule 提供。
func DecodeJSONItem(dec *json.Decoder, field string, index int, dst any, rule string) error {
	err := dec.Decode(dst)
	if err == nil {
		if rule == "" {
			err = binding.Validator.ValidateStruct(dst)
		} else if v, ok := binding.Validator.Engine().(*validator.Validate); ok {
			err = v.Var(dst, rule)
		} else {
			err = errors.New("無法驗證清單欄位")
		}
	}
	if err == nil {
		return nil
	}
	return &jsonItemError{path: fmt.Sprintf("%s[%d]", field, index), err: err}
}

type jsonItemError struct {
	path string
	err  error
}

func (e *jsonItemError) Error() string { return e.path + ": " + e.err.Error() }
func (e *jsonItemError) Unwrap() error { return e.err }

// BindQuery 解析並驗證 query 參數（用 `form` tag），放進 dst。
func BindQuery(c *gin.Context, dst any) error {
	recordBinding(c, bindQuery, dst)
	if err := c.ShouldBindQuery(dst); err != nil {
		return bindError(err, "query")
	}
	return nil
}

// BindURI 解析並驗證路徑參數（用 `uri` tag），放進 dst。
func BindURI(c *gin.Context, dst any) error {
	recordBinding(c, bindURI, dst)
	if err := c.ShouldBindUri(dst); err != nil {
		return bindError(err, "path")
	}
	return nil
}

// bindError 把解析與驗證錯誤轉成帶有欄位細節的 REQUEST_VALIDATION_FAILED。
// 欄位訊息使用台灣繁體中文，前端仍以錯誤碼作為主要判斷依據。
func bindError(err error, where string) error {
	if IsBodyTooLarge(err) {
		return apperr.ErrBodyTooLarge
	}
	var fields []apperr.FieldError
	var ves validator.ValidationErrors
	var ute *json.UnmarshalTypeError
	var item *jsonItemError
	if errors.As(err, &item) {
		where = item.path
	}
	path := func(field string) string {
		if field == "" {
			return where
		}
		if item != nil {
			return where + "." + field
		}
		return field
	}
	switch {
	case errors.As(err, &ves):
		for _, fe := range ves {
			fields = append(fields, apperr.FieldError{
				Field:   path(fieldPath(fe.Namespace())),
				Code:    apperr.CodeRequestValidationFailed,
				Message: rule(fe),
			})
		}
	case errors.As(err, &ute):
		fields = append(fields, apperr.FieldError{
			Field: path(ute.Field), Code: apperr.CodeRequestValidationFailed, Message: unmarshalTypeMessage(ute),
		})
	default:
		fields = append(fields, apperr.FieldError{Field: where, Code: apperr.CodeRequestValidationFailed, Message: decodeErrorMessage(err)})
	}
	return apperr.ErrValidation.WithCause(err).WithFields(fields...)
}

// unmarshalTypeMessage 將 JSON 型別錯誤轉為不暴露內部 Go 型別名稱的中文訊息。
func unmarshalTypeMessage(ute *json.UnmarshalTypeError) string {
	if ute.Type == nil {
		return "欄位型別不正確"
	}
	switch ute.Type.Kind() {
	case reflect.String:
		return "欄位型別必須為字串"
	case reflect.Bool:
		return "欄位型別必須為布林值"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "欄位型別必須為整數"
	case reflect.Float32, reflect.Float64:
		return "欄位型別必須為數字"
	case reflect.Slice, reflect.Array:
		if ute.Type.PkgPath() == "" {
			return "欄位型別必須為陣列"
		}
	}
	return "欄位型別不正確"
}

// decodeErrorMessage 將底層解碼錯誤轉為不暴露內部細節的台灣繁體中文說明。
func decodeErrorMessage(err error) string {
	switch {
	case errors.Is(err, io.EOF):
		return "請求內容不能為空"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "請求內容不完整"
	}
	var syntaxErr *json.SyntaxError
	if errors.As(err, &syntaxErr) {
		return "JSON 格式不正確"
	}
	var numErr *strconv.NumError
	if errors.As(err, &numErr) {
		return "數值格式不正確"
	}
	return "請求格式不正確"
}

// fieldPath 去掉 struct 型別名稱："CreatePartyRequest.slots[0].role" → "slots[0].role"。
func fieldPath(ns string) string {
	if _, rest, ok := strings.Cut(ns, "."); ok {
		return rest
	}
	return ns
}

// rule 把驗證失敗的規則轉成台灣繁體中文欄位說明。
func rule(fe validator.FieldError) string {
	switch fe.Tag() {
	case "required":
		return "此欄位為必填"
	case "uuid":
		return "必須為有效的 UUID"
	case "min":
		switch fe.Kind() {
		case reflect.String:
			return fmt.Sprintf("長度不能少於 %s 個字元", fe.Param())
		case reflect.Slice, reflect.Array, reflect.Map:
			return fmt.Sprintf("數量不能少於 %s 筆", fe.Param())
		default:
			return fmt.Sprintf("數值不能小於 %s", fe.Param())
		}
	case "max":
		switch fe.Kind() {
		case reflect.String:
			return fmt.Sprintf("長度不能超過 %s 個字元", fe.Param())
		case reflect.Slice, reflect.Array, reflect.Map:
			return fmt.Sprintf("數量不能超過 %s 筆", fe.Param())
		default:
			return fmt.Sprintf("數值不能大於 %s", fe.Param())
		}
	default:
		if fe.Param() == "" {
			return fmt.Sprintf("不符合驗證規則 %s", fe.Tag())
		}
		return fmt.Sprintf("不符合驗證規則 %s=%s", fe.Tag(), fe.Param())
	}
}
