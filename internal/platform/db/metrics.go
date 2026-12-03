// 用途：把資料庫連線池的狀態（連線數、等待次數等）匯出成 Prometheus 監控指標 db_pool_*。

package db

import (
	"github.com/prometheus/client_golang/prometheus"
)

// poolCollector 把 pgxpool 的統計資料匯出成 db_pool_* 指標（docs/framework/09 §3）。
type poolCollector struct {
	pool *Pool

	maxConns, totalConns, idleConns, acquiredConns *prometheus.Desc
	acquireCount, acquireDuration, emptyAcquire    *prometheus.Desc
}

// NewPoolCollector 回傳連線池的 Prometheus collector。
func NewPoolCollector(pool *Pool) prometheus.Collector {
	d := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc("db_pool_"+name, help, nil, nil)
	}
	return &poolCollector{
		pool:            pool,
		maxConns:        d("max_conns", "Maximum size of the connection pool."),
		totalConns:      d("total_conns", "Connections currently open."),
		idleConns:       d("idle_conns", "Idle connections."),
		acquiredConns:   d("acquired_conns", "Connections currently in use."),
		acquireCount:    d("acquire_total", "Successful connection acquisitions."),
		acquireDuration: d("acquire_duration_seconds_total", "Time spent acquiring connections."),
		emptyAcquire:    d("empty_acquire_total", "Acquisitions that had to wait because the pool was empty."),
	}
}

// Describe 實作 prometheus.Collector，列出所有指標的描述。
func (c *poolCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.maxConns, c.totalConns, c.idleConns, c.acquiredConns, c.acquireCount, c.acquireDuration, c.emptyAcquire} {
		ch <- d
	}
}

// Collect 實作 prometheus.Collector，每次抓取時讀取連線池目前的統計值。
func (c *poolCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.pool.Stat()
	ch <- prometheus.MustNewConstMetric(c.maxConns, prometheus.GaugeValue, float64(s.MaxConns()))
	ch <- prometheus.MustNewConstMetric(c.totalConns, prometheus.GaugeValue, float64(s.TotalConns()))
	ch <- prometheus.MustNewConstMetric(c.idleConns, prometheus.GaugeValue, float64(s.IdleConns()))
	ch <- prometheus.MustNewConstMetric(c.acquiredConns, prometheus.GaugeValue, float64(s.AcquiredConns()))
	ch <- prometheus.MustNewConstMetric(c.acquireCount, prometheus.CounterValue, float64(s.AcquireCount()))
	ch <- prometheus.MustNewConstMetric(c.acquireDuration, prometheus.CounterValue, s.AcquireDuration().Seconds())
	ch <- prometheus.MustNewConstMetric(c.emptyAcquire, prometheus.CounterValue, float64(s.EmptyAcquireCount()))
}
