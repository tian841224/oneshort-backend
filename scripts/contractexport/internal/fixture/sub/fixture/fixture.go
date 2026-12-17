// Package fixture 與上層 fixture 同名，用來驗證不同 Go 型別產生同名 schema 時匯出會失敗；只供測試使用。
package fixture

// Kind 與上層 fixture.Kind 都會命名為 FixtureKind。
type Kind string

// Kind 的值。
const KindX Kind = "x"
