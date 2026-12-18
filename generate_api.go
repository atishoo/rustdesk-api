package main

// @title 卡皮远控管理控制台 API
// @version 1.0
// @BasePath /
// @securityDefinitions.apikey token
// @in header
// @name api-token

//go:generate swag init -g cmd/apimain.go --output docs/api --instanceName api --exclude http/controller/admin
//go:generate swag init -g generate_api.go --output docs/admin --instanceName admin --exclude http/controller/api
//go:generate go run cmd/apimain.go
