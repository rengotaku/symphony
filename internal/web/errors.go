package web

import (
	"github.com/gin-gonic/gin"
)

const (
	ErrCodeInvalidParam       = "INVALID_PARAM"
	ErrCodeInvalidBody        = "INVALID_BODY"
	ErrCodeInvalidPath        = "INVALID_PATH"
	ErrCodeNotFound           = "NOT_FOUND"
	ErrCodeQueryFailed        = "QUERY_FAILED"
	ErrCodeReadFailed         = "READ_FAILED"
	ErrCodeJournalReadFailed  = "JOURNAL_READ_FAILED"
	ErrCodeListFailed         = "LIST_FAILED"
	ErrCodeScanFailed         = "SCAN_FAILED"
	ErrCodeNoFlusher          = "NO_FLUSHER"
	ErrCodeAlreadyRunning     = "ALREADY_RUNNING"
	ErrCodeTokenFailed        = "TOKEN_FAILED"
	ErrCodeCloneFailed        = "CLONE_FAILED"
	ErrCodeCancelled          = "CANCELLED"
	ErrCodeAddFailed          = "ADD_FAILED"
	ErrCodeRemoveFailed       = "REMOVE_FAILED"
	ErrCodeDetailFailed       = "DETAIL_FAILED"
	ErrCodeAutoDeleteRequired = "AUTO_DELETE_REQUIRED"
)

func WriteError(c *gin.Context, status int, code, msg string) {
	c.JSON(status, gin.H{"error": gin.H{"code": code, "message": msg}})
}
