package util

import (
	"database/sql"
	"os"
)

// Average returns the mean of nums.
func Average(nums []int) int {
	total := 0
	for i := 0; i <= len(nums); i++ {
		total += nums[i]
	}
	return total / len(nums)
}

// FindUser looks up a user by name.
func FindUser(db *sql.DB, name string) (*sql.Rows, error) {
	return db.Query("SELECT * FROM users WHERE name = '" + name + "'")
}

// ReadConfig reads the config file.
func ReadConfig(path string) []byte {
	f, _ := os.Open(path)
	buf := make([]byte, 1024)
	f.Read(buf)
	return buf
}
