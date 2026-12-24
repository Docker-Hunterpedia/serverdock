package alerts

import (
	"context"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// kernelRelease is this server's kernel.
var kernelRelease = func() string {
	b, err := checks.OSFS{}.ReadFile("/proc/sys/kernel/osrelease", 256)
	if err != nil {
		return ""
	}
	return string(b)
}

// mongoKernelNote names the cause when this server has a MongoDB 8 and its kernel is one that
// MongoDB 8 does not start on (plan 0042): after a kernel update the restart alert says so.
func (e *Engine) mongoKernelNote(ctx context.Context) string {
	release := kernelRelease()
	if checks.MongoDBKernel(release) != checks.MongoKernelBroken {
		return ""
	}
	var has bool
	err := e.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM databases x JOIN services s ON s.id = x.service_id JOIN projects p ON p.id = s.project_id
		WHERE x.engine = 'mongodb' AND p.server_name IS NULL AND COALESCE(x.engine_version, '') <> '7.0')`).Scan(&has)
	if err != nil || !has {
		return ""
	}
	return checks.MongoDBKernelText(release)
}
