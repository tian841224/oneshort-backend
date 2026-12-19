// 用途：測試用的契約核對掛點。開啟時記錄 handler 實際綁定的型別與回應，交給 ContractChecker 比對路由宣告；
// 正式組裝不設定 ContractChecker，不記錄綁定也不緩衝回應。

package httpx

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"

	"github.com/gin-gonic/gin"
)

// ContractChecker 接收每次請求的綁定與回應，比對路由宣告與 API 契約。
type ContractChecker interface {
	CheckContract(ContractExchange)
}

// ContractExchange 是一次請求的核對資料。Bound 是 handler 實際綁定的型別（已去除指標）。
type ContractExchange struct {
	Route      Route
	Bound      BoundTypes
	HandlerRan bool
	Status     int
	Header     http.Header
	Body       []byte
}

// BoundTypes 依綁定來源記錄型別：Request 是 JSON body，Query 與 URI 是查詢與路徑參數。
type BoundTypes struct {
	Request, Query, URI []reflect.Type
}

// BindingProblems 比對實際綁定的型別與路由宣告。綁定了沒宣告或不同的型別一律回報；
// 宣告了卻沒綁定只在 handler 執行完成並回 2xx、且不是冪等重放時回報。
func (e ContractExchange) BindingProblems() []string {
	succeeded := e.HandlerRan && e.Status >= 200 && e.Status < 300 && e.Header.Get(IdempotentReplayedHeader) == ""
	var out []string
	check := func(source string, declared any, bound []reflect.Type) {
		want := declaredType(declared)
		if want == reflect.TypeFor[NoBody]() {
			want = nil
		}
		for _, got := range bound {
			switch {
			case want == nil:
				out = append(out, fmt.Sprintf("%s 綁定了 %s，但路由沒有宣告", source, got))
			case got != want:
				out = append(out, fmt.Sprintf("%s 綁定了 %s，但路由宣告 %s", source, got, want))
			}
		}
		if want != nil && len(bound) == 0 && succeeded {
			out = append(out, fmt.Sprintf("%s 宣告了 %s，但 handler 沒有綁定", source, want))
		}
	}
	check("Request", e.Route.Request, e.Bound.Request)
	check("Query", e.Route.Query, e.Bound.Query)
	check("URI", e.Route.URI, e.Bound.URI)
	return out
}

func declaredType(v any) reflect.Type {
	if v == nil {
		return nil
	}
	return derefType(reflect.TypeOf(v))
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

const contractKey = "httpx.contract"

type contractRecord struct {
	bound      BoundTypes
	handlerRan bool
	paused     bool
}

func contractRecordFrom(c *gin.Context) *contractRecord {
	v, ok := c.Get(contractKey)
	if !ok {
		return nil
	}
	rec, _ := v.(*contractRecord)
	return rec
}

type bindSource int

const (
	bindBody bindSource = iota
	bindQuery
	bindURI
)

// recordBinding 在開啟契約核對時記下綁定的型別。
func recordBinding(c *gin.Context, src bindSource, dst any) {
	rec := contractRecordFrom(c)
	if rec == nil || rec.paused {
		return
	}
	t := derefType(reflect.TypeOf(dst))
	switch src {
	case bindBody:
		rec.bound.Request = append(rec.bound.Request, t)
	case bindQuery:
		rec.bound.Query = append(rec.bound.Query, t)
	case bindURI:
		rec.bound.URI = append(rec.bound.URI, t)
	}
}

// contractCheck 必須是路由的第一個 middleware，才能收到被限流、驗證與權限擋下的回應。
func contractCheck(rt Route, checker ContractChecker) gin.HandlerFunc {
	return func(c *gin.Context) {
		rec := &contractRecord{}
		c.Set(contractKey, rec)
		w := &teeWriter{ResponseWriter: c.Writer}
		c.Writer = w
		c.Next()
		checker.CheckContract(ContractExchange{
			Route: rt, Bound: rec.bound, HandlerRan: rec.handlerRan,
			Status: w.Status(), Header: w.Header().Clone(), Body: w.body.Bytes(),
		})
	}
}

// withoutBindingRecord 執行不屬於 handler 的檢查（例如重放前的權限檢查），期間的綁定不列入核對。
func withoutBindingRecord(c *gin.Context, fn HandlerFunc) error {
	rec := contractRecordFrom(c)
	if rec != nil {
		rec.paused = true
		defer func() { rec.paused = false }()
	}
	return fn(c)
}

// markHandlerRan 在 handler 開始執行時記錄，用來區分被中介層擋下或冪等重放的回應。
func markHandlerRan(h HandlerFunc) HandlerFunc {
	return func(c *gin.Context) error {
		if rec := contractRecordFrom(c); rec != nil {
			rec.handlerRan = true
		}
		return h(c)
	}
}

// teeWriter 在寫出回應的同時保留一份 body。
type teeWriter struct {
	gin.ResponseWriter
	body bytes.Buffer
}

func (w *teeWriter) Write(b []byte) (int, error) {
	w.body.Write(b)
	return w.ResponseWriter.Write(b)
}

func (w *teeWriter) WriteString(s string) (int, error) {
	w.body.WriteString(s)
	return w.ResponseWriter.WriteString(s)
}
