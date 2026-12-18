@echo off
rmdir /s /q release
go env -w GO111MODULE=on
go env -w GOPROXY=https://goproxy.cn,direct
go env -w CGO_ENABLED=1
go env -w GOOS=windows
go env -w GOARCH=amd64
where swag >nul 2>&1
if not errorlevel 1 (
    go generate -run swag generate_api.go || exit /b 1
)
go build -o release/apimain.exe cmd/apimain.go
if errorlevel 1 exit /b 1
robocopy resources release\resources /E /XD "%CD%\resources\admin" node_modules
if errorlevel 8 exit /b 1
xcopy docs release\docs /E /I /Y
xcopy conf release\conf /E /I /Y
mkdir release\runtime
mkdir release\data
