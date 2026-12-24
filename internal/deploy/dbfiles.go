package deploy

import "slices"

// DatabaseSettingsFiles are the files a new database of the engine gets; nil for none. They
// are also the only files services.files_set takes for a managed database (plan 0042).
func DatabaseSettingsFiles(engine string) []FileIn {
	switch engine {
	case "clickhouse":
		return clickhouseFiles()
	case "mongodb":
		// mongosh, which the image and ServerDock run, asks its maker for updates.
		return []FileIn{{Path: "/etc/mongosh.conf", Content: "mongosh:\n  updateURL: \"\"\n  enableTelemetry: false\n"}}
	}
	return nil
}

// clickhouseFiles are the two settings files of a new ClickHouse: the ports nobody uses are
// closed, it is set as its maker advises for under 16 GB (measured in step C1), it sends
// no reports to its maker, and its logs are bounded: the server's to 3 files of 10 MB at
// warnings, the query log to 3 days, and the other logs that grow are off.
func clickhouseFiles() []FileIn {
	return []FileIn{
		{Path: "/etc/clickhouse-server/config.d/serverdock.xml", Content: `<clickhouse>
  <mysql_port remove="1"/>
  <postgresql_port remove="1"/>
  <interserver_http_port remove="1"/>
  <mark_cache_size>268435456</mark_cache_size>
  <send_crash_reports>
    <enabled>false</enabled>
    <send_logical_errors>false</send_logical_errors>
  </send_crash_reports>
  <logger>
    <level>warning</level>
    <size>10M</size>
    <count>3</count>
  </logger>
  <query_log>
    <ttl>event_date + INTERVAL 3 DAY DELETE</ttl>
  </query_log>
  <asynchronous_metric_log remove="1"/>
  <background_schedule_pool_log remove="1"/>
  <error_log remove="1"/>
  <metric_log remove="1"/>
  <part_log remove="1"/>
  <processors_profile_log remove="1"/>
  <query_metric_log remove="1"/>
  <query_thread_log remove="1"/>
  <query_views_log remove="1"/>
  <text_log remove="1"/>
  <trace_log remove="1"/>
</clickhouse>
`},
		{Path: "/etc/clickhouse-server/users.d/serverdock.xml", Content: `<clickhouse>
  <profiles>
    <default>
      <max_threads>1</max_threads>
      <max_block_size>8192</max_block_size>
      <max_download_threads>1</max_download_threads>
      <input_format_parallel_parsing>0</input_format_parallel_parsing>
      <output_format_parallel_formatting>0</output_format_parallel_formatting>
    </default>
  </profiles>
</clickhouse>
`},
	}
}

// databaseFiles judges a files_set of a managed database: the engine's own files, or, when
// they were lost with the master key, an empty list, which writes them again.
func databaseFiles(engine string, in []FileIn, lost bool) ([]FileIn, bool) {
	own := DatabaseSettingsFiles(engine)
	if lost && len(in) == 0 {
		return own, true
	}
	same := slices.EqualFunc(in, own, func(a, b FileIn) bool {
		return a.Path == b.Path && a.Content == b.Content && !a.Secret && !a.Keep && (a.Mode == "" || a.Mode == "0444")
	})
	return own, same
}
