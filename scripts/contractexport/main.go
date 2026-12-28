// 用途：從 Go 程式碼匯出 API 契約 api/openapi.json（OpenAPI 3.1），內容是各路由宣告的請求與回應型別、
// 即時事件、WebSocket 操作與錯誤碼。make contract 寫入檔案；make check-contract 以 -check 比對已提交的
// 檔案與程式碼是否一致。
//
// 用法：go run ./scripts/contractexport [-root .] [-out api/openapi.json] [-check]
package main

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/scripts/internal/errcodes"
)

func main() {
	root := flag.String("root", ".", "repo 根目錄")
	out := flag.String("out", filepath.Join("api", "openapi.json"), "輸出檔；相對路徑以 -root 為基準")
	check := flag.Bool("check", false, "只比對輸出檔是否與程式碼一致，不寫入")
	flag.Parse()
	if err := run(*root, *out, *check); err != nil {
		fmt.Fprintln(os.Stderr, "contractexport:", err)
		os.Exit(1)
	}
}

func run(root, out string, check bool) error {
	in, err := projectInput(root)
	if err != nil {
		return err
	}
	doc, warnings, err := build(in)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, "警告：", w)
	}
	b, err := render(doc)
	if err != nil {
		return err
	}
	path := out
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, out)
	}
	if check {
		current, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("讀取 %s：%w（先執行 make contract）", out, err)
		}
		if !bytes.Equal(current, b) {
			return fmt.Errorf("%s 與程式碼不一致，執行 make contract 後提交", out)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

// projectInput 收集專案實際的路由、WebSocket 操作、即時事件與錯誤碼。
func projectInput(root string) (input, error) {
	codes, err := errcodes.All(root)
	if err != nil {
		return input{}, err
	}
	evs := maps.Clone(events.All)
	for k, v := range realtime.ContractEvents() {
		if _, dup := evs[k]; dup {
			return input{}, fmt.Errorf("即時事件 %s 同時定義在 events 與 realtime", k)
		}
		evs[k] = v
	}
	return input{
		Groups:     app.ContractRouteGroups(),
		Ops:        app.ContractClientOps(),
		Events:     evs,
		ErrorCodes: codes,
		FieldEnums: payloadFieldEnums(),
		DataUnions: notificationUnions(),
		Root:       root,
	}, nil
}
