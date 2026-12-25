module github.com/radix29/pgms

go 1.27.4

require (
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.24.1
	github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0
	github.com/clipperhouse/displaywidth v0.11.0
	github.com/gdamore/tcell/v3 v3.6.0
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761
	github.com/jackc/pgx/v5 v5.14.0
	github.com/radix29/gokit v0.0.3
	github.com/radix29/gotuipic v0.0.4
	github.com/radix29/pgmo v0.0.0-20261225232023-1656f69c161f
	github.com/radix29/tuikit v0.3.0
	golang.org/x/image v0.49.0
	golang.org/x/term v0.49.0
)

require (
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.1 // indirect
	github.com/AzureAD/microsoft-authentication-library-for-go v1.10.1 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/gdamore/encoding v1.0.1 // indirect
	github.com/golang-jwt/jwt/v5 v5.4.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/puddle/v2 v2.2.4 // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/lucasb-eyer/go-colorful v1.5.0 // indirect
	github.com/pkg/browser v0.0.0-20240102092130-5ac0b6a4141c // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/radix29/gokit => ../gokit

replace github.com/radix29/pgmo => ../pgmo

replace github.com/radix29/tuikit => ../tuikit
