//go:build !uipreview

package main

// previewActive — в обычной сборке демо-режима нет.
func previewActive() bool { return false }

// previewFill — заглушка обычной сборки.
func (a *App) previewFill() {}
