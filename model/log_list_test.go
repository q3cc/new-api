package model

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// TestLogListingCountIsCappedDatabaseMatrix verifies that user log listings
// report at most logSearchCountLimit rows in total, while the admin listing
// keeps the exact total and both keep exact page contents.
func TestLogListingCountIsCappedDatabaseMatrix(t *testing.T) {
	for _, dialect := range []string{"sqlite", "mysql", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			var driver gorm.Dialector
			switch dialect {
			case "sqlite":
				driver = sqlite.Open(":memory:")
			case "mysql":
				dsn := os.Getenv("TEST_MYSQL_DSN")
				if dsn == "" {
					t.Skip("TEST_MYSQL_DSN is not configured")
				}
				driver = mysql.Open(dsn)
			case "postgres":
				dsn := os.Getenv("TEST_POSTGRES_DSN")
				if dsn == "" {
					t.Skip("TEST_POSTGRES_DSN is not configured")
				}
				driver = postgres.Open(dsn)
			}
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			previousType := common.LogDatabaseType()
			common.SetLogDatabaseType(common.DatabaseType(dialect))
			t.Cleanup(func() {
				common.SetLogDatabaseType(previousType)
				assert.NoError(t, sqlDB.Close())
			})
			versionSQL := "SELECT version()"
			if dialect == "sqlite" {
				versionSQL = "SELECT sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionSQL).Scan(&version).Error)
			t.Logf("database version: %s", version)

			switch dialect {
			case "postgres":
				db = db.Begin()
				require.NoError(t, db.Error)
				t.Cleanup(func() { assert.NoError(t, db.Rollback().Error) })
				schemaName := fmt.Sprintf("log_list_test_%d", time.Now().UnixNano())
				require.NoError(t, db.Exec("CREATE SCHEMA ?", clause.Table{Name: schemaName}).Error)
				require.NoError(t, db.Exec("SET LOCAL search_path TO ?", clause.Table{Name: schemaName}).Error)
			case "mysql":
				if db.Migrator().HasTable(&Log{}) {
					t.Skip("the MySQL test database already has a logs table")
				}
				t.Cleanup(func() { assert.NoError(t, db.Migrator().DropTable(&Log{})) })
			}
			previousLogDB := LOG_DB
			LOG_DB = db
			t.Cleanup(func() { LOG_DB = previousLogDB })
			require.NoError(t, db.AutoMigrate(&Log{}))

			consume := make([]Log, logSearchCountLimit+5)
			for i := range consume {
				consume[i] = Log{UserId: 1, CreatedAt: int64(1000 + i), Type: LogTypeConsume}
			}
			require.NoError(t, db.CreateInBatches(consume, 500).Error)
			errorLogs := []Log{
				{UserId: 1, CreatedAt: 50, Type: LogTypeError},
				{UserId: 2, CreatedAt: 60, Type: LogTypeError},
				{UserId: 1, CreatedAt: 70, Type: LogTypeError},
			}
			require.NoError(t, db.Create(&errorLogs).Error)

			ctx := context.Background()
			logs, total, err := GetAllLogs(ctx, LogFilter{Type: LogTypeConsume}, 0, 3)
			require.NoError(t, err)
			assert.EqualValues(t, logSearchCountLimit+5, total, "administrators see the exact total")
			require.Len(t, logs, 3)
			assert.Equal(t, int64(1000+logSearchCountLimit+4), logs[0].CreatedAt)

			logs, total, err = GetAllLogs(ctx, LogFilter{Type: LogTypeError}, 0, 10)
			require.NoError(t, err)
			assert.EqualValues(t, 3, total)
			require.Len(t, logs, 3)
			assert.Equal(t, int64(70), logs[0].CreatedAt)

			logs, total, err = GetUserLogs(ctx, 1, LogFilter{Type: LogTypeError}, 0, 10)
			require.NoError(t, err)
			assert.EqualValues(t, 2, total)
			assert.Len(t, logs, 2)

			_, total, err = GetUserLogs(ctx, 1, LogFilter{Type: LogTypeConsume}, 0, 10)
			require.NoError(t, err)
			assert.EqualValues(t, logSearchCountLimit, total)

			canceled, cancel := context.WithCancel(ctx)
			cancel()
			_, _, err = GetAllLogs(canceled, LogFilter{Type: LogTypeConsume}, 0, 10)
			assert.Error(t, err, "a request that went away must not keep its log queries running")
		})
	}
}
