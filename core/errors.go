package core

import (
	"errors"
	"fmt"
)

// ErrCode 是跨进程（rpc / api）唯一的错误码集合。
type ErrCode string

const (
	ErrBadRequest   ErrCode = "BAD_REQUEST"
	ErrUnauthorized ErrCode = "UNAUTHORIZED"
	ErrNotFound     ErrCode = "NOT_FOUND"
	ErrRange        ErrCode = "RANGE"
	ErrUnsupported  ErrCode = "UNSUPPORTED"
	ErrInternal     ErrCode = "INTERNAL"
)

// Error 是 core 唯一的错误类型；线上以 {"ok":false,"code","msg"} 出现。
type Error struct {
	Code ErrCode `json:"code"`
	Msg  string  `json:"msg"`
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Msg == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Msg
}

// E 构造 *Error；format 不含格式化动词时原样作为 Msg。
func E(code ErrCode, format string, args ...any) *Error {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &Error{Code: code, Msg: msg}
}

// CodeOf 取错误码；未分类的错误一律算 INTERNAL，nil 返回空串。
func CodeOf(err error) ErrCode {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) && e != nil {
		return e.Code
	}
	return ErrInternal
}
