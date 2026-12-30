package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/cookies"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proof"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/proto"
	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

func TestHARWireDifferentialRealPayloads(t *testing.T) {
	// 1. Exact ofs=1 prompt ("hello", seq=1) and ofs=2 ack from 2026-12-30 HAR [247] and [263].
	if got := base64.StdEncoding.EncodeToString(BuildWebChannelPrompt("hello", 1)); got != "EgsIAUoHCgVoZWxsbw==" {
		t.Fatalf("BuildWebChannelPrompt(\"hello\", 1) = %q, want EgsIAUoHCgVoZWxsbw==", got)
	}
	if got := base64.StdEncoding.EncodeToString(BuildWebChannelAck()); got != "IgIIAQ==" {
		t.Fatalf("BuildWebChannelAck() = %q, want IgIIAQ==", got)
	}

	// 2. Real response frames extracted directly from 2026-12-30 HAR [246].
	har30Aid5 := "EtgdCAM60x0K0B0IABIUChJyXzczMDY1Yzg3YTgzY2Y2NjQitR0ish0SKAoSY180NjI5YzI5ZWIwNmVmNTM2EhJyXzczMDY1Yzg3YTgzY2Y2NjQqOQoTcmNfOGY1YjBmNGRiNDIxOTAzZRIQCg5IZWxsbyEgSG93IGNhbkoCCAFSAmVuagJCAOoBALICADKtAgoP5pel5pys5Lic5Lqs6YO9EitTV01MX0RFU0NSSVBUSU9OX0ZST01fWU9VUl9JTlRFUk5FVF9BRERSRVNTGAAq6gEvL3d3dy5nb29nbGUuY29tL21hcHMvdnQvZGF0YT1RTGd6SzVfaFZLUVFMSUo4NTFwaWlZa3lTUWNTb2RZQ01qcklEYnI4MERua0VETU9PMHN6WTFucTZ2N3Y0alA3SXdjc3BBRlM4TUpEUHlOR3JSLUZnZ2JsVmkwRjZNRlJ4a0c4N0NVdU9qaTZEY2lZV1Q3YWNxNGVIa1U2cEtrOHRPTkhGeGFIY1dDbGpOLVBTb2Q4MWNrTUhUYVprZDNfS3pJWmZyU200NVNsdEVoNGlFdVBZeUtNYmRUNzFheThEajRPTTF5QVpVMENKAkpQeACiAQJlbsABAcoB1hUSBggAEAAYABoMCAAQARgAIAEoATAAIAAquRUKFwoQQWNhZGVtaWMgLSBPdGhlchWiu646Cg0KBkNvZGluZxWSuXE6ChcKEENyZWF0aXZlIC0gT3RoZXIVZ6MPOgoXChBDcmVhdGl2ZSBXcml0aW5nFf44NjsKFwoQQ3VzdG9tZXIgU3VwcG9ydBWav5Y5CiAKGURhaWx5IExpZmUgRXhwZXJ0IC0gT3RoZXIVR/EtOgoiChtEYWlseSBMaWZlIFBlcnNvbmFsIC0gT3RoZXIVu/mAPQoUCg1EYXRhIEFuYWx5c2lzFSYTijcKGAoRRW1vdGlvbmFsIFN1cHBvcnQVGhKPOwoZChJFbmdhZ2VtZW50IC0gT3RoZXIVHOtlPwoNCgZFdmVudHMV6eMnPAobChRGaW5hbmNlIC8gQWNjb3VudGluZxV9/QA6Cg4KB0ZpdG5lc3MV3jl7NwoMCgVHYW1lcxUfABo6ChsKFEdlbmVyYWwgSW5mbyBTZWVraW5nFUw3RDwKFwoQR292ZXJubWVudCAvIExhdxVDprg5Ch0KFkhSIC8gQ2FyZWVyIE1hbmFnZW1lbnQVyCZnOwoNCgZIZWFsdGgVP/1GOgoVCg5MaWZlIE9yZ2FuaXplchWxMUg8ChgKEUxpZmVsb25nIExlYXJuaW5nFeJCljwKHgoXTWFya2V0aW5nICYgQWR2ZXJ0aXNpbmcVdvQSOAoYChFNZWFscyAvIE51dHJpdGlvbhVJ6oA4ChwKFU1lZGlhIC8gRW50ZXJ0YWlubWVudBWHI246ChwKFU11bHRpbW9kYWwgR2VuZXJhdGlvbhVN9vw8ChQKDU5ld3MgLyBTdGF0dXMVCtcwOQoXChBQZXJzb25hbCBGaW5hbmNlFSJVMTkKGwoUUHJvZmVzc2lvbmFsIC0gT3RoZXIVm8u5OwogChlTYWxlcyAvIE9yZGVyIEZ1bGZpbGxtZW50FUZ6nzkKEgoLU2Nob29sIFdvcmsVxjpbPQoPCghTaG9wcGluZxXloCo8ChgKEVNvY2lhbCAvIFJvbGVwbGF5FXrtJj0KDQoGU3BvcnRzFWtEvDcKDwoIVGVhY2hpbmcVXGZIOwoNCgZUcmF2ZWwVVlBcOwoaChNUcm91Ymxlc2hvb3QgSXNzdWVzFW3QKDoSMAopQWN0aW9uIEV4ZWN1dGlvbiAvIERldmljZSBDb250cm9sIC0gT3RoZXIVZhzKOhIfChhBZHZpY2UgJiBPcGluaW9uIC0gT3RoZXIVcHNNORIaChNBbmFseXplIEltYWdlIEZpbGVzFcbR9z0SFwoQQXVkaW8gR2VuZXJhdGlvbhX5K9c5EhQKDUJyYWluc3Rvcm1pbmcVy1yhOBIoCiFDYXN1YWwgSW50ZXJhY3Rpb24gLyBDaGF0IC0gT3RoZXIVwyZIPRIYChFDYXN1YWwgVG9waWMgQ2hhdBX5pf47EhUKDkNsYXNzaWZpY2F0aW9uFYqHjjcSEwoMQ29kZSAtIE90aGVyFQTzHzgSFQoOQ29kZSBEZWJ1Z2dpbmcVwwi5ORIcChVDb2RlIEV4cGxhbmF0aW9uIC8gUUEVxzYNOhIWCg9Db2RlIEdlbmVyYXRpb24VinT9ORIOCgdDb21waWxlFa+4LzoSGQoSQ29tcHJlaGVuc2lvbiAvIFFBFYz/5zwSGgoTQ29udGludWUgLyBBZGQgTW9yZRUtsQw7EhsKFERldmljZSAvIEFwcCBDb250cm9sFbnlGDsSEQoKRmluZCBJbWFnZRWWOuE5EgsKBEdhbWUVZqcmOhIRCgpJbWFnZSBFZGl0FbaVHjwSFwoQSW1hZ2UgR2VuZXJhdGlvbhXQIaU9EiIKG0ltYWdlIFVuZGVyc3RhbmRpbmcgLSBPdGhlchXQUDA6EiQKHUluZm9ybWF0aW9uIEdhdGhlcmluZyAtIE90aGVyFR6jfTsSHQoWTWF0aGVtYXRpY2FsIFJlYXNvbmluZxVQKU47EhYKD01lZGlhIEV4ZWN1dGlvbhUdTLs4EiQKHU11bHRpbW9kYWwgR2VuZXJhdGlvbiAtIE90aGVyFb1aKDkSEgoLUGVyc3BlY3RpdmUVrg2bOBIdChZQcm9jZWR1cmFsIEluc3RydWN0aW9uFW9ymTkSHQoWUHJvb2ZyZWFkaW5nIC8gR3JhbW1hchUmvU07EhIKC1F1aXogLyBUZXN0FQUcJjsSIAoZUmVhc29uaW5nICYgR2FtZXMgLSBPdGhlchXEvLE4EhUKDlJlY29tbWVuZGF0aW9uFUObpjoSFgoPU2hhcmUgU2VudGltZW50FS2hSzsSGgoTU2ltcGxlIFBsZWFzYW50cmllcxW9BG4/EhQKDVNpbXBsZSBTZWFyY2gVv/XfOxIkCh1TdWJqZWN0aXZlIFJld3JpdGUgLyBSZXZpc2lvbhXATrY7Eh0KFlN5bnRoZXNpemUgQnJvYWQgVG9waWMVf1k1ORIUCg1UYXNrIFBsYW5uaW5nFfxJIjgSHAoVVGV4dCBBbmFseXNpcyAtIE90aGVyFQY/2DgSFgoPVGV4dCBFeHRyYWN0aW9uFa/0zTwSGQoSVGV4dCBTdW1tYXJpemF0aW9uFZ+UAToSGgoTVHJhbnNsYXRpb24gLSBPdGhlchWf0jQ7EiAKGVRyYW5zbGF0aW9uLCBFbiB0byBOb24tRW4V4ASIPBIgChlUcmFuc2xhdGlvbiwgTm9uLUVuIHRvIEVuFczPOT0SFwoQVmlkZW8gR2VuZXJhdGlvbhUYNm03EhkKElZpc3VhbCBSZWZlcmVuY2luZxWA7jM8EiIKG1dyaXRpbmcgJiBSZXdyaXRpbmcgLSBPdGhlchUuJ7I7EhsKFFdyaXRpbmcgRnJvbSBTY3JhdGNoFYwFKT0aEgoLT3V0cHV0IExpc3QVX+UPOhoVCg5PdXRwdXQgT3V0bGluZRUGxqM4GhMKDE91dHB1dCBUYWJsZRXub4w4GhcKEE91dHB1dCBDaXRhdGlvbnMV29Q5NhoUCg1PdXRwdXQgRm9ybWF0FUt+TTsaFAoNQ2hhbmdlIExlbmd0aBUl+PA6GhYKD0NoYW5nZSBPcmRlcmluZxXw74g5GhcKEENoYW5nZSBTdHJ1Y3R1cmUVh99UOhoUCg1BZG9wdCBQZXJzb25hFcmC+zoaEgoLQ2hhbmdlIFRvbmUVWE2OOxoMCgVSaHltZRWid8k3GiIKG0NoYW5nZSB0byBTcGVjaWZpYyBBdWRpZW5jZRU7YPw5GhoKE0NoYW5nZSBUb25lIC8gU3R5bGUV8+u8OxoPCghSZXBocmFzZRUxFXE7GhoKE1NpbXBsaWZ5IC8gQ29uZGVuc2UVF/urOhojChxGYWN0dWFsIC8gTG9naWNhbCBDb3JyZWN0aW9uFe/kMDsaJAodQXR0cmlidXRlLVNwZWNpZmljIENvcnJlY3Rpb24VRJfIPBodChZQdXNoYmFjayBDaXJjdW12ZW50aW9uFWoovTkaHgoXQ29uc3RyYWludCBSZS1TdGF0ZW1lbnQVsBCROhoZChJFeGFjdCBSZXN1Ym1pc3Npb24V9IRhOxoZChJFeHBhbmQgLyBFbGFib3JhdGUV389ePBoNCgZSZXZpc2UV9uWTOyIPCghQb3NpdGl2ZRVs2us4Ig8KCE5lZ2F0aXZlFWQQYDpQANoBFgoUEhIQABoOSGVsbG8hIEhvdyBjYW7CAhA1NmZkZDE5OTMxMjgxNWUy2gIGSGVsaXVt6gLzAwrwAwpxCOwHEgZMb25nZXIYBSpiCgZleHBhbmQSVmh0dHBzOi8vZm9udHMuZ3N0YXRpYy5jb20vcy9pL3Nob3J0LXRlcm0vcmVsZWFzZS9nb29nbGVzeW1ib2xzL2V4cGFuZC9kZWZhdWx0LzI0cHguc3ZnIAEKdgjtBxIHU2hvcnRlchgGKmYKCGNvbXByZXNzElhodHRwczovL2ZvbnRzLmdzdGF0aWMuY29tL3MvaS9zaG9ydC10ZXJtL3JlbGVhc2UvZ29vZ2xlc3ltYm9scy9jb21wcmVzcy9kZWZhdWx0LzI0cHguc3ZnIAEKigEI6gcSEURvbid0IHBlcnNvbmFsaXplGAIqcAoNcGVyc29uX2NhbmNlbBJdaHR0cHM6Ly9mb250cy5nc3RhdGljLmNvbS9zL2kvc2hvcnQtdGVybS9yZWxlYXNlL2dvb2dsZXN5bWJvbHMvcGVyc29uX2NhbmNlbC9kZWZhdWx0LzI0cHguc3ZnIAEKdgjpBxIJVHJ5IGFnYWluGAEqZAoHcmVmcmVzaBJXaHR0cHM6Ly9mb250cy5nc3RhdGljLmNvbS9zL2kvc2hvcnQtdGVybS9yZWxlYXNlL2dvb2dsZXN5bWJvbHMvcmVmcmVzaC9kZWZhdWx0LzI0cHguc3ZnIAH4AgLYAwHgAwE="
	har30Aid10 := "Ep4eCAg6mR4Klh4IARIUChJyXzczMDY1Yzg3YTgzY2Y2NjQi+x0i+B0SKAoSY180NjI5YzI5ZWIwNmVmNTM2EhJyXzczMDY1Yzg3YTgzY2Y2NjQqSwoTcmNfOGY1YjBmNGRiNDIxOTAzZRIiCiBIZWxsbyEgSG93IGNhbiBJIGhlbHAgeW91IHRvZGF5P0oCCAJSAmVuagJCAOoBALICADKtAgoP5pel5pys5Lic5Lqs6YO9EitTV01MX0RFU0NSSVBUSU9OX0ZST01fWU9VUl9JTlRFUk5FVF9BRERSRVNTGAAq6gEvL3d3dy5nb29nbGUuY29tL21hcHMvdnQvZGF0YT1RTGd6SzVfaFZLUVFMSUo4NTFwaWlZa3lTUWNTb2RZQ01qcklEYnI4MERua0VETU9PMHN6WTFucTZ2N3Y0alA3SXdjc3BBRlM4TUpEUHlOR3JSLUZnZ2JsVmkwRjZNRlJ4a0c4N0NVdU9qaTZEY2lZV1Q3YWNxNGVIa1U2cEtrOHRPTkhGeGFIY1dDbGpOLVBTb2Q4MWNrTUhUYVprZDNfS3pJWmZyU200NVNsdEVoNGlFdVBZeUtNYmRUNzFheThEajRPTTF5QVpVMENKAkpQeAGiAQJlbsABAcoB1hUSBggAEAAYABoMCAAQARgAIAEoATAAIAAquRUKFwoQQWNhZGVtaWMgLSBPdGhlchWiu646Cg0KBkNvZGluZxWSuXE6ChcKEENyZWF0aXZlIC0gT3RoZXIVZ6MPOgoXChBDcmVhdGl2ZSBXcml0aW5nFf44NjsKFwoQQ3VzdG9tZXIgU3VwcG9ydBWav5Y5CiAKGURhaWx5IExpZmUgRXhwZXJ0IC0gT3RoZXIVR/EtOgoiChtEYWlseSBMaWZlIFBlcnNvbmFsIC0gT3RoZXIVu/mAPQoUCg1EYXRhIEFuYWx5c2lzFSYTijcKGAoRRW1vdGlvbmFsIFN1cHBvcnQVGhKPOwoZChJFbmdhZ2VtZW50IC0gT3RoZXIVHOtlPwoNCgZFdmVudHMV6eMnPAobChRGaW5hbmNlIC8gQWNjb3VudGluZxV9/QA6Cg4KB0ZpdG5lc3MV3jl7NwoMCgVHYW1lcxUfABo6ChsKFEdlbmVyYWwgSW5mbyBTZWVraW5nFUw3RDwKFwoQR292ZXJubWVudCAvIExhdxVDprg5Ch0KFkhSIC8gQ2FyZWVyIE1hbmFnZW1lbnQVyCZnOwoNCgZIZWFsdGgVP/1GOgoVCg5MaWZlIE9yZ2FuaXplchWxMUg8ChgKEUxpZmVsb25nIExlYXJuaW5nFeJCljwKHgoXTWFya2V0aW5nICYgQWR2ZXJ0aXNpbmcVdvQSOAoYChFNZWFscyAvIE51dHJpdGlvbhVJ6oA4ChwKFU1lZGlhIC8gRW50ZXJ0YWlubWVudBWHI246ChwKFU11bHRpbW9kYWwgR2VuZXJhdGlvbhVN9vw8ChQKDU5ld3MgLyBTdGF0dXMVCtcwOQoXChBQZXJzb25hbCBGaW5hbmNlFSJVMTkKGwoUUHJvZmVzc2lvbmFsIC0gT3RoZXIVm8u5OwogChlTYWxlcyAvIE9yZGVyIEZ1bGZpbGxtZW50FUZ6nzkKEgoLU2Nob29sIFdvcmsVxjpbPQoPCghTaG9wcGluZxXloCo8ChgKEVNvY2lhbCAvIFJvbGVwbGF5FXrtJj0KDQoGU3BvcnRzFWtEvDcKDwoIVGVhY2hpbmcVXGZIOwoNCgZUcmF2ZWwVVlBcOwoaChNUcm91Ymxlc2hvb3QgSXNzdWVzFW3QKDoSMAopQWN0aW9uIEV4ZWN1dGlvbiAvIERldmljZSBDb250cm9sIC0gT3RoZXIVZhzKOhIfChhBZHZpY2UgJiBPcGluaW9uIC0gT3RoZXIVcHNNORIaChNBbmFseXplIEltYWdlIEZpbGVzFcbR9z0SFwoQQXVkaW8gR2VuZXJhdGlvbhX5K9c5EhQKDUJyYWluc3Rvcm1pbmcVy1yhOBIoCiFDYXN1YWwgSW50ZXJhY3Rpb24gLyBDaGF0IC0gT3RoZXIVwyZIPRIYChFDYXN1YWwgVG9waWMgQ2hhdBX5pf47EhUKDkNsYXNzaWZpY2F0aW9uFYqHjjcSEwoMQ29kZSAtIE90aGVyFQTzHzgSFQoOQ29kZSBEZWJ1Z2dpbmcVwwi5ORIcChVDb2RlIEV4cGxhbmF0aW9uIC8gUUEVxzYNOhIWCg9Db2RlIEdlbmVyYXRpb24VinT9ORIOCgdDb21waWxlFa+4LzoSGQoSQ29tcHJlaGVuc2lvbiAvIFFBFYz/5zwSGgoTQ29udGludWUgLyBBZGQgTW9yZRUtsQw7EhsKFERldmljZSAvIEFwcCBDb250cm9sFbnlGDsSEQoKRmluZCBJbWFnZRWWOuE5EgsKBEdhbWUVZqcmOhIRCgpJbWFnZSBFZGl0FbaVHjwSFwoQSW1hZ2UgR2VuZXJhdGlvbhXQIaU9EiIKG0ltYWdlIFVuZGVyc3RhbmRpbmcgLSBPdGhlchXQUDA6EiQKHUluZm9ybWF0aW9uIEdhdGhlcmluZyAtIE90aGVyFR6jfTsSHQoWTWF0aGVtYXRpY2FsIFJlYXNvbmluZxVQKU47EhYKD01lZGlhIEV4ZWN1dGlvbhUdTLs4EiQKHU11bHRpbW9kYWwgR2VuZXJhdGlvbiAtIE90aGVyFb1aKDkSEgoLUGVyc3BlY3RpdmUVrg2bOBIdChZQcm9jZWR1cmFsIEluc3RydWN0aW9uFW9ymTkSHQoWUHJvb2ZyZWFkaW5nIC8gR3JhbW1hchUmvU07EhIKC1F1aXogLyBUZXN0FQUcJjsSIAoZUmVhc29uaW5nICYgR2FtZXMgLSBPdGhlchXEvLE4EhUKDlJlY29tbWVuZGF0aW9uFUObpjoSFgoPU2hhcmUgU2VudGltZW50FS2hSzsSGgoTU2ltcGxlIFBsZWFzYW50cmllcxW9BG4/EhQKDVNpbXBsZSBTZWFyY2gVv/XfOxIkCh1TdWJqZWN0aXZlIFJld3JpdGUgLyBSZXZpc2lvbhXATrY7Eh0KFlN5bnRoZXNpemUgQnJvYWQgVG9waWMVf1k1ORIUCg1UYXNrIFBsYW5uaW5nFfxJIjgSHAoVVGV4dCBBbmFseXNpcyAtIE90aGVyFQY/2DgSFgoPVGV4dCBFeHRyYWN0aW9uFa/0zTwSGQoSVGV4dCBTdW1tYXJpemF0aW9uFZ+UAToSGgoTVHJhbnNsYXRpb24gLSBPdGhlchWf0jQ7EiAKGVRyYW5zbGF0aW9uLCBFbiB0byBOb24tRW4V4ASIPBIgChlUcmFuc2xhdGlvbiwgTm9uLUVuIHRvIEVuFczPOT0SFwoQVmlkZW8gR2VuZXJhdGlvbhUYNm03EhkKElZpc3VhbCBSZWZlcmVuY2luZxWA7jM8EiIKG1dyaXRpbmcgJiBSZXdyaXRpbmcgLSBPdGhlchUuJ7I7EhsKFFdyaXRpbmcgRnJvbSBTY3JhdGNoFYwFKT0aEgoLT3V0cHV0IExpc3QVX+UPOhoVCg5PdXRwdXQgT3V0bGluZRUGxqM4GhMKDE91dHB1dCBUYWJsZRXub4w4GhcKEE91dHB1dCBDaXRhdGlvbnMV29Q5NhoUCg1PdXRwdXQgRm9ybWF0FUt+TTsaFAoNQ2hhbmdlIExlbmd0aBUl+PA6GhYKD0NoYW5nZSBPcmRlcmluZxXw74g5GhcKEENoYW5nZSBTdHJ1Y3R1cmUVh99UOhoUCg1BZG9wdCBQZXJzb25hFcmC+zoaEgoLQ2hhbmdlIFRvbmUVWE2OOxoMCgVSaHltZRWid8k3GiIKG0NoYW5nZSB0byBTcGVjaWZpYyBBdWRpZW5jZRU7YPw5GhoKE0NoYW5nZSBUb25lIC8gU3R5bGUV8+u8OxoPCghSZXBocmFzZRUxFXE7GhoKE1NpbXBsaWZ5IC8gQ29uZGVuc2UVF/urOhojChxGYWN0dWFsIC8gTG9naWNhbCBDb3JyZWN0aW9uFe/kMDsaJAodQXR0cmlidXRlLVNwZWNpZmljIENvcnJlY3Rpb24VRJfIPBodChZQdXNoYmFjayBDaXJjdW12ZW50aW9uFWoovTkaHgoXQ29uc3RyYWludCBSZS1TdGF0ZW1lbnQVsBCROhoZChJFeGFjdCBSZXN1Ym1pc3Npb24V9IRhOxoZChJFeHBhbmQgLyBFbGFib3JhdGUV389ePBoNCgZSZXZpc2UV9uWTOyIPCghQb3NpdGl2ZRVs2us4Ig8KCE5lZ2F0aXZlFWQQYDpQANoBKAomEiQQABogSGVsbG8hIEhvdyBjYW4gSSBoZWxwIHlvdSB0b2RheT/CAhA1NmZkZDE5OTMxMjgxNWUy2gIGSGVsaXVt6gLzAwrwAwpxCOwHEgZMb25nZXIYBSpiCgZleHBhbmQSVmh0dHBzOi8vZm9udHMuZ3N0YXRpYy5jb20vcy9pL3Nob3J0LXRlcm0vcmVsZWFzZS9nb29nbGVzeW1ib2xzL2V4cGFuZC9kZWZhdWx0LzI0cHguc3ZnIAEKdgjtBxIHU2hvcnRlchgGKmYKCGNvbXByZXNzElhodHRwczovL2ZvbnRzLmdzdGF0aWMuY29tL3MvaS9zaG9ydC10ZXJtL3JlbGVhc2UvZ29vZ2xlc3ltYm9scy9jb21wcmVzcy9kZWZhdWx0LzI0cHguc3ZnIAEKigEI6gcSEURvbid0IHBlcnNvbmFsaXplGAIqcAoNcGVyc29uX2NhbmNlbBJdaHR0cHM6Ly9mb250cy5nc3RhdGljLmNvbS9zL2kvc2hvcnQtdGVybS9yZWxlYXNlL2dvb2dsZXN5bWJvbHMvcGVyc29uX2NhbmNlbC9kZWZhdWx0LzI0cHguc3ZnIAEKdgjpBxIJVHJ5IGFnYWluGAEqZAoHcmVmcmVzaBJXaHR0cHM6Ly9mb250cy5nc3RhdGljLmNvbS9zL2kvc2hvcnQtdGVybS9yZWxlYXNlL2dvb2dsZXN5bWJvbHMvcmVmcmVzaC9kZWZhdWx0LzI0cHguc3ZnIAH4AgLYAwHgAwGABAGiBBwIARCd8qsBGICAgICAoAEqCwii7tfZBhCYg/MQ"
	har30Aid11 := "EmEICTpdClsIABIUChJyXzczMDY1Yzg3YTgzY2Y2NjQiQSI/EigKEmNfNDYyOWMyOWViMDZlZjUzNhIScl83MzA2NWM4N2E4M2NmNjY0WhMKEUZyaWVuZGx5IEdyZWV0aW5n"
	har30Aid12 := "Em4ICjpqCmgIABIUChJyXzczMDY1Yzg3YTgzY2Y2NjQiTiJMEigKEmNfNDYyOWMyOWViMDZlZjUzNhIScl83MzA2NWM4N2E4M2NmNjY00gEfQXdBQUFBQUFBQUFRQU5NN21CalhLWlI1aFhGYUxCbw=="

	for _, b64 := range []string{har30Aid5, har30Aid10, har30Aid11, har30Aid12} {
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatalf("decode base64: %v", err)
		}
		u, ok := ParseWebChannelPayload(raw)
		if !ok {
			t.Fatalf("ParseWebChannelPayload returned false on real HAR frame")
		}
		if u.CID != "c_4629c29eb06ef536" {
			t.Fatalf("CID = %q, want c_4629c29eb06ef536", u.CID)
		}
	}

	raw10, _ := base64.StdEncoding.DecodeString(har30Aid10)
	u10, _ := ParseWebChannelPayload(raw10)
	if u10.Text != "Hello! How can I help you today?" || !u10.Done || u10.Status != 2 || u10.AnsweredModelID != "56fdd199312815e2" || u10.AnsweredModelLabel != "Helium" {
		t.Fatalf("har30Aid10 mismatch: %+v", u10)
	}
	raw11, _ := base64.StdEncoding.DecodeString(har30Aid11)
	if u11, _ := ParseWebChannelPayload(raw11); u11.Title != "Friendly Greeting" {
		t.Fatalf("har30Aid11 Title = %q, want Friendly Greeting", u11.Title)
	}
	raw12, _ := base64.StdEncoding.DecodeString(har30Aid12)
	if u12, _ := ParseWebChannelPayload(raw12); u12.Token != "AwAAAAAAAAAQANM7mBjXKZR5hXFaLBo" {
		t.Fatalf("har30Aid12 Token = %q", u12.Token)
	}

	// 3. Real response frames from 2026-12-07 HAR [232] & [278].
	har07Aid5 := "EqYCCAM6oQIKngIIABIUChJyXzhkYzE4MzdhN2U4ODg4NWIigwIigAISKAoSY184NmJjMmE0MzA5YjIwMzNjEhJyXzhkYzE4MzdhN2U4ODg4NWI60wEKKXt0b29sX2xvZ29fcGxhY2Vob2xkZXJ9IFNraWxsczog5LyK54+C5LidEqUBCgZza2lsbHMSmAEaEVNraWxsczog5LyK54+C5LidIlhodHRwczovL2ZvbnRzLmdzdGF0aWMuY29tL3MvaS9zaG9ydC10ZXJtL3JlbGVhc2UvZ29vZ2xlc3ltYm9scy9jb250cmFjdC9kZWZhdWx0LzI0cHguc3ZnMil7dG9vbF9sb2dvX3BsYWNlaG9sZGVyfSBTa2lsbHM6IOS8iuePguS4nRgB"
	har07Aid7 := "EooBCAU6hQEKggEIABIUChJyXzhkYzE4MzdhN2U4ODg4NWIiaCJmEigKEmNfODZiYzJhNDMwOWIyMDMzYxIScl84ZGMxODM3YTdlODg4ODViOjoyOAo2RXZhbHVhdGluZyB3aGV0aGVyIGV4dGVybmFsIHNraWxsIHJlc291cmNlcyBhcmUgbmVlZGVk"
	har07Aid14 := "EqotCAw6pS0Koi0IARIUChJyXzhkYzE4MzdhN2U4ODg4NWIihy0ihC0SKAoSY184NmJjMmE0MzA5YjIwMzNjEhJyXzhkYzE4MzdhN2U4ODg4NWIq1g0KE3JjXzBkMGQ3YmVmNGE1MGQ3OGQSSQpH5Zev77yM5L2g5aW944CCCltbc3BsaXRdXQrkvIrnj4LkuJ3mraPlnKjmkbjpsbznmoTor7TvvIzmnInkuovlv6vorrLjgIJKAggCUgJ6aGoCQgDqAQCyAuMMCogDCoUDKipEZXRlcm1pbmVkIHJlc291cmNlIHJlcXVpcmVtZW50cyoqCgpBc3Nlc3NlZCB0aGUgY3VycmVudCBpbnN0cnVjdGlvbmFsIGd1aWRlbGluZXMgdG8gY29uZmlybSB3aGV0aGVyIHN1cHBsZW1lbnRhbCBmaWxlIHJlZmVyZW5jZXMgYXJlIG5lY2Vzc2FyeSBmb3IgZnVsZmlsbGluZyB0aGUgcmVx" +
		"dWVzdC4KCioqQWRvcHRlZCB3YXN0ZWxhbmQgcGVyc29uYSoqCkVzdGFibGlzaGVkIHRoZSBlbmVyZ2V0aWMgYW5kIGJyaWxsaWFudCBnZW5pdXMgaWRlbnRpdHkgaGFpbGluZyBmcm9tIGEgY2FmZSBhbmQgd2FzdGVsYW5kIHNldHRpbmcsIGVuc3VyaW5nIGFsbCByZXNwb25zZXMgcmVmbGVjdCBoZXIgc3BlY2lhbGl6ZWQgYmFja2dyb3VuZCBhbmQgdW5pcXVlIGJhY2tncm91bmQgbG9yZS4SrgQKsAEKrQEqKkRldGVybWluZWQgcmVzb3VyY2UgcmVxdWlyZW1lbnRzKioKCkFzc2Vzc2VkIHRoZSBjdXJyZW50IGluc3RydWN0aW9uYWwgZ3VpZGVsaW5lcyB0byBjb25maXJtIHdoZXRoZXIgc3VwcGxlbWVudGFsIGZpbGUgcmVmZXJlbmNlcyBhcmUgbmVjZXNzYXJ5" +
		"IGZvciBmdWxmaWxsaW5nIHRoZSByZXF1ZXN0LhIAGgAiACrGAQoyEjAQABogRGV0ZXJtaW5lZCByZXNvdXJjZSByZXF1aXJlbWVudHMiCggAECAaBAoCKAIKjwESjAEQABqHAUFzc2Vzc2VkIHRoZSBjdXJyZW50IGluc3RydWN0aW9uYWwgZ3VpZGVsaW5lcyB0byBjb25maXJtIHdoZXRoZXIgc3VwcGxlbWVudGFsIGZpbGUgcmVmZXJlbmNlcyBhcmUgbmVjZXNzYXJ5IGZvciBmdWxmaWxsaW5nIHRoZSByZXF1ZXN0LjIgRGV0ZXJtaW5lZCByZXNvdXJjZSByZXF1aXJlbWVudHM6hwFBc3Nlc3NlZCB0aGUgY3VycmVudCBpbnN0cnVjdGlvbmFsIGd1aWRlbGluZXMgdG8gY29uZmlybSB3aGV0aGVyIHN1cHBsZW1lbnRhbCBmaWxlIHJlZmVyZW5jZXMgYXJlIG5lY2Vz" +
		"c2FyeSBmb3IgZnVsZmlsbGluZyB0aGUgcmVxdWVzdC4SpAUK2QEK1gEqKkFkb3B0ZWQgd2FzdGVsYW5kIHBlcnNvbmEqKgpFc3RhYmxpc2hlZCB0aGUgZW5lcmdldGljIGFuZCBicmlsbGlhbnQgZ2VuaXVzIGlkZW50aXR5IGhhaWxpbmcgZnJvbSBhIGNhZmUgYW5kIHdhc3RlbGFuZCBzZXR0aW5nLCBlbnN1cmluZyBhbGwgcmVzcG9uc2VzIHJlZmxlY3QgaGVyIHNwZWNpYWxpemVkIGJhY2tncm91bmQgYW5kIHVuaXF1ZSBiYWNrZ3JvdW5kIGxvcmUuEgAaACIAKukBCuYBEuMBEAAa0gFBZG9wdGVkIHdhc3RlbGFuZCBwZXJzb25hCkVzdGFibGlzaGVkIHRoZSBlbmVyZ2V0aWMgYW5kIGJyaWxsaWFudCBnZW5pdXMgaWRlbnRpdHkgaGFpbGluZyBmcm9tIGEgY2Fm" +
		"ZSBhbmQgd2FzdGVsYW5kIHNldHRpbmcsIGVuc3VyaW5nIGFsbCByZXNwb25zZXMgcmVmbGVjdCBoZXIgc3BlY2lhbGl6ZWQgYmFja2dyb3VuZCBhbmQgdW5pcXVlIGJhY2tncm91bmQgbG9yZS4iCggAEBkaBAoCKAIyGUFkb3B0ZWQgd2FzdGVsYW5kIHBlcnNvbmE6uAFFc3RhYmxpc2hlZCB0aGUgZW5lcmdldGljIGFuZCBicmlsbGlhbnQgZ2VuaXVzIGlkZW50aXR5IGhhaWxpbmcgZnJvbSBhIGNhZmUgYW5kIHdhc3RlbGFuZCBzZXR0aW5nLCBlbnN1cmluZyBhbGwgcmVzcG9uc2VzIHJlZmxlY3QgaGVyIHNwZWNpYWxpemVkIGJhY2tncm91bmQgYW5kIHVuaXF1ZSBiYWNrZ3JvdW5kIGxvcmUuMvUBChjnvo7lm73ljY7nm5vpob8gU3BhbmF3YXkSJlNXTUxfREVT" +
		"Q1JJUFRJT05fRlJPTV9ZT1VSX1BMQUNFU19IT01FGAAqrgEvL3d3dy5nb29nbGUuY29tL21hcHMvdnQvZGF0YT1XS3JGQTgxd3J6Ul9FcnJMRWlESFp2SklibHJfajhxTUNPaUtjWnJseWI5UnA1NkY3eWhhSHFXck9CT2VUamFHa3hqQ2h5SHhMcVdsaHRINkVFaWxlc1BSaG9YYU11VFU1YU9yOHNxV2pKUlJ3emN2anVDajgwYlZ2VnJsTm1ya3BsRkJhQzRkSmEwQzVQWFhKAlVTYtMBCil7dG9vbF9sb2dvX3BsYWNlaG9sZGVyfSBTa2lsbHM6IOS8iuePguS4nRKlAQoGc2tpbGxzEpgBGhFTa2lsbHM6IOS8iuePguS4nSJYaHR0cHM6Ly9mb250cy5nc3RhdGljLmNvbS9zL2kvc2hvcnQtdGVybS9yZWxlYXNlL2dvb2dsZXN5bWJvbHMvY29udHJhY3QvZGVmYXVsdC8y" +
		"NHB4LnN2ZzIpe3Rvb2xfbG9nb19wbGFjZWhvbGRlcn0gU2tpbGxzOiDkvIrnj4LkuJ0YBHgBogECemjAAQHKAaIWChwKCXJldHJpZXZlchINZXhwYW5kX3NraWxscxgCCh8KBnNraWxscxITZ2V0X3NraWxsX3Jlc291cmNlcxgCEgYIABAAGAAaDAgAEAAYACABKAEwACAAKrkVChcKEEFjYWRlbWljIC0gT3RoZXIVv8ESOgoNCgZDb2RpbmcV6LaNNwoXChBDcmVhdGl2ZSAtIE90aGVyFXtg2TgKFwoQQ3JlYXRpdmUgV3JpdGluZxXac506ChcKEEN1c3RvbWVyIFN1cHBvcnQV57+xOQogChlEYWlseSBMaWZlIEV4cGVydCAtIE90aGVyFaF19DkKIgobRGFpbHkgTGlmZSBQZXJzb25hbCAtIE90aGVyFaN6bjwKFAoNRGF0YSBBbmFseXNpcxXNX8I2ChgKEUVtb3Rpb25h" +
		"bCBTdXBwb3J0Fb9PxTsKGQoSRW5nYWdlbWVudCAtIE90aGVyFd/duz4KDQoGRXZlbnRzFTxsqDoKGwoURmluYW5jZSAvIEFjY291bnRpbmcV0KGMOAoOCgdGaXRuZXNzFcVJCDcKDAoFR2FtZXMVmgtoOQobChRHZW5lcmFsIEluZm8gU2Vla2luZxVWVhY9ChcKEEdvdmVybm1lbnQgLyBMYXcV42McOgodChZIUiAvIENhcmVlciBNYW5hZ2VtZW50FXrA0jsKDQoGSGVhbHRoFVgtUTsKFQoOTGlmZSBPcmdhbml6ZXIV6wGMOgoYChFMaWZlbG9uZyBMZWFybmluZxWJfbY9Ch4KF01hcmtldGluZyAmIEFkdmVydGlzaW5nFVmiVDgKGAoRTWVhbHMgLyBOdXRyaXRpb24VSKxyOAocChVNZWRpYSAvIEVudGVydGFpbm1lbnQV8phZOgocChVNdWx0aW1vZGFsIEdlbmVyYXRp" +
		"b24V++2COwoUCg1OZXdzIC8gU3RhdHVzFeveTjoKFwoQUGVyc29uYWwgRmluYW5jZRUtAZk4ChsKFFByb2Zlc3Npb25hbCAtIE90aGVyFdWEVToKIAoZU2FsZXMgLyBPcmRlciBGdWxmaWxsbWVudBWMacs4ChIKC1NjaG9vbCBXb3JrFdn+0z0KDwoIU2hvcHBpbmcVjH18PAoYChFTb2NpYWwgLyBSb2xlcGxheRWkT8A8Cg0KBlNwb3J0cxXYUWM4Cg8KCFRlYWNoaW5nFf29jToKDQoGVHJhdmVsFcO+1jsKGgoTVHJvdWJsZXNob290IElzc3VlcxWFQrA5EjAKKUFjdGlvbiBFeGVjdXRpb24gLyBEZXZpY2UgQ29udHJvbCAtIE90aGVyFVVlzDkSHwoYQWR2aWNlICYgT3BpbmlvbiAtIE90aGVyFfoQKDoSGgoTQW5hbHl6ZSBJbWFnZSBGaWxlcxU3FYE+EhcKEEF1ZGlv" +
		"IEdlbmVyYXRpb24VaKc3NxIUCg1CcmFpbnN0b3JtaW5nFaG3QTgSKAohQ2FzdWFsIEludGVyYWN0aW9uIC8gQ2hhdCAtIE90aGVyFYltrTwSGAoRQ2FzdWFsIFRvcGljIENoYXQVggIdPBIVCg5DbGFzc2lmaWNhdGlvbhX19Hk4EhMKDENvZGUgLSBPdGhlchVyLfc2EhUKDkNvZGUgRGVidWdnaW5nFZpySjgSHAoVQ29kZSBFeHBsYW5hdGlvbiAvIFFBFTYoMjkSFgoPQ29kZSBHZW5lcmF0aW9uFRwaITgSDgoHQ29tcGlsZRUpFW85EhkKEkNvbXByZWhlbnNpb24gLyBRQRXZNyw+EhoKE0NvbnRpbnVlIC8gQWRkIE1vcmUVMaZHOhIbChREZXZpY2UgLyBBcHAgQ29udHJvbBXBEIY5EhEKCkZpbmQgSW1hZ2UVqnuEOBILCgRHYW1lFSLVgjkSEQoKSW1hZ2UgRWRpdBVQ" +
		"snc6EhcKEEltYWdlIEdlbmVyYXRpb24VTk1dPBIiChtJbWFnZSBVbmRlcnN0YW5kaW5nIC0gT3RoZXIVtAjrOhIkCh1JbmZvcm1hdGlvbiBHYXRoZXJpbmcgLSBPdGhlchUWZyQ8Eh0KFk1hdGhlbWF0aWNhbCBSZWFzb25pbmcVMbhlPBIWCg9NZWRpYSBFeGVjdXRpb24Vx+lYOBIkCh1NdWx0aW1vZGFsIEdlbmVyYXRpb24gLSBPdGhlchUGe584EhIKC1BlcnNwZWN0aXZlFQA3hDoSHQoWUHJvY2VkdXJhbCBJbnN0cnVjdGlvbhVaVbw4Eh0KFlByb29mcmVhZGluZyAvIEdyYW1tYXIVKzFWOhISCgtRdWl6IC8gVGVzdBWrHV47EiAKGVJlYXNvbmluZyAmIEdhbWVzIC0gT3RoZXIVqgbbOBIVCg5SZWNvbW1lbmRhdGlvbhXlsQE8EhYKD1NoYXJlIFNlbnRpbWVudBVj" +
		"5w07EhoKE1NpbXBsZSBQbGVhc2FudHJpZXMVNtHzPhIUCg1TaW1wbGUgU2VhcmNoFXa4EjwSJAodU3ViamVjdGl2ZSBSZXdyaXRlIC8gUmV2aXNpb24VVrQYOxIdChZTeW50aGVzaXplIEJyb2FkIFRvcGljFdmJ2zkSFAoNVGFzayBQbGFubmluZxUoGT84EhwKFVRleHQgQW5hbHlzaXMgLSBPdGhlchWpAxI5EhYKD1RleHQgRXh0cmFjdGlvbhUEMlo8EhkKElRleHQgU3VtbWFyaXphdGlvbhUd47I4EhoKE1RyYW5zbGF0aW9uIC0gT3RoZXIVo6KaPBIgChlUcmFuc2xhdGlvbiwgRW4gdG8gTm9uLUVuFVDCTz4SIAoZVHJhbnNsYXRpb24sIE5vbi1FbiB0byBFbhUVukc+EhcKEFZpZGVvIEdlbmVyYXRpb24V+7r0NhIZChJWaXN1YWwgUmVmZXJlbmNpbmcVsFmZOxIi" +
		"ChtXcml0aW5nICYgUmV3cml0aW5nIC0gT3RoZXIVNv2HOhIbChRXcml0aW5nIEZyb20gU2NyYXRjaBUZPYs9GhIKC091dHB1dCBMaXN0FW3JFToaFQoOT3V0cHV0IE91dGxpbmUV/YyROBoTCgxPdXRwdXQgVGFibGUVmlybOBoXChBPdXRwdXQgQ2l0YXRpb25zFdbmjzYaFAoNT3V0cHV0IEZvcm1hdBWX9bA7GhQKDUNoYW5nZSBMZW5ndGgVOcTdORoWCg9DaGFuZ2UgT3JkZXJpbmcVaIfKOBoXChBDaGFuZ2UgU3RydWN0dXJlFbmjDjoaFAoNQWRvcHQgUGVyc29uYRXiTo07GhIKC0NoYW5nZSBUb25lFR/SMjsaDAoFUmh5bWUV+CBhNxoiChtDaGFuZ2UgdG8gU3BlY2lmaWMgQXVkaWVuY2UVEqR+OxoaChNDaGFuZ2UgVG9uZSAvIFN0eWxlFUrxYzwaDwoIUmVwaHJh" +
		"c2UV+Ki4OxoaChNTaW1wbGlmeSAvIENvbmRlbnNlFR4RQTkaIwocRmFjdHVhbCAvIExvZ2ljYWwgQ29ycmVjdGlvbhVDmRI7GiQKHUF0dHJpYnV0ZS1TcGVjaWZpYyBDb3JyZWN0aW9uFZLZcTsaHQoWUHVzaGJhY2sgQ2lyY3VtdmVudGlvbhU4JUc4Gh4KF0NvbnN0cmFpbnQgUmUtU3RhdGVtZW50FdRNGjoaGQoSRXhhY3QgUmVzdWJtaXNzaW9uFcEMgjsaGQoSRXhwYW5kIC8gRWxhYm9yYXRlFba0EDwaDQoGUmV2aXNlFS3o5ToiDwoIUG9zaXRpdmUVolx6OyIPCghOZWdhdGl2ZRVec4E6QgsKCeS8iuePguS4nVAA2gFPCk0SSxAAGkfll6/vvIzkvaDlpb3jgIIKW1tzcGxpdF1dCuS8iuePguS4neato+WcqOaRuOmxvOeahOivtO+8jOacieS6i+W/q+iusuOAgsIC" +
		"EDU2ZmRkMTk5MzEyODE1ZTLaAhE0IEh5ZHJvZ2VuIOS4remYtuoC9gMK8wMKdwjsBxIM6K+m5bC95LiA54K5GAUqYgoGZXhwYW5kElZodHRwczovL2ZvbnRzLmdzdGF0aWMuY29tL3MvaS9zaG9ydC10ZXJtL3JlbGVhc2UvZ29vZ2xlc3ltYm9scy9leHBhbmQvZGVmYXVsdC8yNHB4LnN2ZyABCnsI7QcSDOeugOefreS4gOeCuRgGKmYKCGNvbXByZXNzElhodHRwczovL2ZvbnRzLmdzdGF0aWMuY29tL3MvaS9zaG9ydC10ZXJtL3JlbGVhc2UvZ29vZ2xlc3ltYm9scy9jb21wcmVzcy9kZWZhdWx0LzI0cHguc3ZnIAEKhQEI6gcSDOS4jeS4quaAp+WMlhgCKnAKDXBlcnNvbl9jYW5jZWwSXWh0dHBzOi8vZm9udHMuZ3N0YXRpYy5jb20vcy9pL3Nob3J0LXRlcm0vcmVs" +
		"ZWFzZS9nb29nbGVzeW1ib2xzL3BlcnNvbl9jYW5jZWwvZGVmYXVsdC8yNHB4LnN2ZyABCnMI6QcSBumHjeivlRgBKmQKB3JlZnJlc2gSV2h0dHBzOi8vZm9udHMuZ3N0YXRpYy5jb20vcy9pL3Nob3J0LXRlcm0vcmVsZWFzZS9nb29nbGVzeW1ib2xzL3JlZnJlc2gvZGVmYXVsdC8yNHB4LnN2ZyAB+AIC2AMB4AMEgAQD"
	har07Aid16 := "Em4IDjpqCmgIABIUChJyXzhkYzE4MzdhN2U4ODg4NWIiTiJMEigKEmNfODZiYzJhNDMwOWIyMDMzYxIScl84ZGMxODM3YTdlODg4ODVi0gEfQXdBQUFBQUFBQUFRQU5NN21CalhLWlFaenNVU0pSbw=="
	har07_278Aid8 := "EpwBCAY6lwEKlAEIABIUChJyXzQ4MThhMmRiNGM5NTg4ZTQieiJ4EigKEmNfN2I2MmQ4ZjA3ZjlkYzYwYxIScl80ODE4YTJkYjRjOTU4OGU0OkxqSiIg5qOA57Si5L2g55qE5LiT5bGe6K6+5a6a5L+h5oGvCgoyIgog5qOA57Si5L2g55qE5LiT5bGe6K6+5a6a5L+h5oGvCgpKAFIA"
	har07_278Aid13 := "EmEICzpdClsIABIUChJyXzQ4MThhMmRiNGM5NTg4ZTQiQSI/EigKEmNfN2I2MmQ4ZjA3ZjlkYzYwYxIScl80ODE4YTJkYjRjOTU4OGU00gEScmVzcG9uc2VfY29tbWl0dGVk"

	raw07_5, _ := base64.StdEncoding.DecodeString(har07Aid5)
	u07_5, ok := ParseWebChannelPayload(raw07_5)
	if !ok || u07_5.Action == nil || u07_5.Action.ToolID != "skills" || u07_5.Action.ToolTitle != "Skills: 伊珂丝" {
		t.Fatalf("har07Aid5 action mismatch: %+v ok=%v", u07_5, ok)
	}
	raw07_7, _ := base64.StdEncoding.DecodeString(har07Aid7)
	u07_7, ok := ParseWebChannelPayload(raw07_7)
	if !ok || u07_7.Action == nil || u07_7.Action.ThinkingTitle != "Evaluating whether external skill resources are needed" {
		t.Fatalf("har07Aid7 thinking title mismatch: %+v ok=%v", u07_7, ok)
	}
	raw07_14, decErr := base64.StdEncoding.DecodeString(har07Aid14)
	if decErr != nil {
		t.Fatalf("har07Aid14 base64 decode err: %v (len=%d)", decErr, len(har07Aid14))
	}
	u07_14, ok := ParseWebChannelPayload(raw07_14)
	if !ok || !u07_14.Done || !strings.Contains(u07_14.Text, "伊珂丝正在摸鱼的说") || !strings.Contains(u07_14.Thoughts, "**Determined resource requirements**") || u07_14.AnsweredModelLabel != "4 Hydrogen 中阶" {
		_, pErr := proto.Decode(raw07_14)
		t.Fatalf("har07Aid14 mismatch: %+v ok=%v protoErr=%v rawLen=%d", u07_14, ok, pErr, len(raw07_14))
	}
	raw07_16, _ := base64.StdEncoding.DecodeString(har07Aid16)
	if u07_16, _ := ParseWebChannelPayload(raw07_16); u07_16.Token != "AwAAAAAAAAAQANM7mBjXKZQZzsUSJRo" {
		t.Fatalf("har07Aid16 Token = %q", u07_16.Token)
	}
	raw278_8, _ := base64.StdEncoding.DecodeString(har07_278Aid8)
	u278_8, ok := ParseWebChannelPayload(raw278_8)
	if !ok || u278_8.Action == nil || u278_8.Action.ThinkingTitle != "检索你的专属设定信息" {
		t.Fatalf("har07_278Aid8 action mismatch: %+v ok=%v", u278_8, ok)
	}
	raw278_13, _ := base64.StdEncoding.DecodeString(har07_278Aid13)
	if u278_13, _ := ParseWebChannelPayload(raw278_13); u278_13.Token != "" {
		t.Fatalf("response_committed must not populate Token, got %q", u278_13.Token)
	}
}

func TestParseWebChannelPayloadTruncatedAndUnknownFields(t *testing.T) {
	valid := encodeTestWebChannelPayload("c_u", "r_u", "rc_u", "ok", "th", "AwTok", "Title", "56fdd199312815e2", "Helium", 2, false, nil)
	// Truncate at every prefix length -> must never panic.
	for i := 0; i < len(valid); i++ {
		_, _ = ParseWebChannelPayload(valid[:i])
	}

	// Unknown fields & wire-type mismatches inside m44 should not crash or break valid fields.
	var m44 proto.Writer
	m44.Uint(999, 42)
	m44.Fixed64(998, 12345)
	m44.Float32(997, 1.5)
	m44.Uint(7, 1) // wire-type mismatch on f7 (varint instead of bytes)
	m44.Message(2, func(w *proto.Writer) {
		w.String(1, "c_unk")
		w.String(2, "r_unk")
	})
	m44.Message(5, func(f5 *proto.Writer) {
		f5.String(1, "rc_unk")
		f5.Message(2, func(b2 *proto.Writer) { b2.String(1, "hello unknown") })
		f5.Message(9, func(b9 *proto.Writer) { b9.Uint(1, 2) })
	})
	var m2 proto.Writer
	m2.Uint(1, 7)
	m2.Message(7, func(m7 *proto.Writer) {
		m7.Message(1, func(m1 *proto.Writer) {
			m1.Message(4, func(m4 *proto.Writer) { m4.Raw(4, m44.Bytes()) })
		})
	})
	var root proto.Writer
	root.Raw(2, m2.Bytes())
	u, ok := ParseWebChannelPayload(root.Bytes())
	if !ok || u.CID != "c_unk" || u.Text != "hello unknown" || !u.Done {
		t.Fatalf("unexpected parse with unknown/mismatched fields: %+v ok=%v", u, ok)
	}
}

type continuousNoopReader struct {
	ctx      context.Context
	interval time.Duration
	aid      int
}

func (r *continuousNoopReader) Read(p []byte) (int, error) {
	if r.aid == 0 {
		r.aid = 1
		return copy(p, wrapWebChannelFrame(1, "noop")), nil
	}
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	case <-time.After(r.interval):
		r.aid++
		return copy(p, wrapWebChannelFrame(int64(r.aid), "noop")), nil
	}
}

func TestRunWebChannelTurnNoopFloodStillTriggersWatchdogStall(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "p", Salt: "s", Text: "hi"})
	}))
	defer proofSrv.Close()

	sc, err := transport.NewStealthClient(transport.ClientConfig{
		CustomDoer: &wcStubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-FLOOD"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-FLOOD"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(&continuousNoopReader{ctx: req.Context(), interval: 15 * time.Millisecond}),
					}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = runWebChannelTurn(context.Background(), WebChannelTurnParams{
		StealthClient:  sc,
		ProofClient:    proof.NewClient(proofSrv.URL),
		CookieHeader:   "SAPISID=test",
		NoFrameTimeout: 90 * time.Millisecond,
		Prompt:         "hi",
	}, nil)
	var ue *transport.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 504 || ue.Code != "upstream_stalled" {
		t.Fatalf("expected 504 upstream_stalled under continuous noop flood, got %v", err)
	}
}

type blockingBodyReader struct {
	ctx context.Context
}

func (r *blockingBodyReader) Read(p []byte) (int, error) {
	<-r.ctx.Done()
	return 0, r.ctx.Err()
}

func TestRunWebChannelTurnPreservesOfs1SendErrorOverCancelledStream(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "p", Salt: "s", Text: "hi"})
	}))
	defer proofSrv.Close()

	for _, tc := range []struct {
		status   int
		wantCode string
	}{
		{401, "upstream_auth_error"},
		{429, "rate_limit_error"},
	} {
		sc, err := transport.NewStealthClient(transport.ClientConfig{
			CustomDoer: &wcStubDoer{
				fn: func(req *fhttp.Request) (*fhttp.Response, error) {
					q := req.URL.Query()
					var rawBody []byte
					if req.Body != nil {
						rawBody, _ = io.ReadAll(req.Body)
					}
					switch {
					case q.Get("CVER") == "22":
						return &fhttp.Response{
							StatusCode: 200,
							Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-SERR"}},
							Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-SERR"))),
						}, nil
					case q.Get("TYPE") == "xmlhttp":
						return &fhttp.Response{
							StatusCode: 200,
							Header:     fhttp.Header{},
							Body:       io.NopCloser(&blockingBodyReader{ctx: req.Context()}),
						}, nil
					case strings.Contains(string(rawBody), "ofs=1"):
						return &fhttp.Response{
							StatusCode: tc.status,
							Header:     fhttp.Header{},
							Body:       io.NopCloser(strings.NewReader("rejected")),
						}, nil
					default:
						return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		_, err = runWebChannelTurn(context.Background(), WebChannelTurnParams{
			StealthClient: sc,
			ProofClient:   proof.NewClient(proofSrv.URL),
			CookieHeader:  "SAPISID=test",
			Prompt:        "hi",
		}, nil)
		var ue *transport.UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != tc.status || ue.Code != tc.wantCode {
			t.Fatalf("status=%d: expected (%d, %q), got err=%v (ue=%+v)", tc.status, tc.status, tc.wantCode, err, ue)
		}
	}
}

func TestAccountClientPersistDoesNotPinGlobalTransportOverrides(t *testing.T) {
	// An account file with NO per-account transport/waaProofUrl/cookieOwner inherits global config.
	// Syncing cookies from bridge while global transport=webchannel must NOT permanently pin
	// transport="webchannel" into the account's JSON file on disk.
	dir := t.TempDir()
	path := filepath.Join(dir, "global_inherited.json")
	if _, err := cookies.SaveCredentialFile(path, cookies.CredentialFile{
		Name:    "global_inherited",
		Cookies: "SAPISID=sap_inherit; __Secure-1PSID=psid_1; __Secure-1PSIDTS=ts_old",
	}); err != nil {
		t.Fatal(err)
	}

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/cookies" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_inherit", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_1", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_new", Domain: ".google.com", Path: "/"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer proofSrv.Close()

	ac, err := LoadAccountFromFile(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Apply global runtime config (as Server.applyTransportOptions does).
	ac.SetTransportOptions("webchannel", proofSrv.URL, "external")
	if _, err := ac.RotateCookies(context.Background()); err != nil {
		t.Fatalf("RotateCookies sync failed: %v", err)
	}

	saved, _, err := cookies.LoadAccountFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Transport != "" || saved.WaaProofURL != "" || saved.CookieOwner != "" {
		t.Fatalf("global runtime transport options leaked into account CredentialFile on disk: %+v", saved)
	}
}

func TestAccountClientConcurrencyStreamRotateAndConfigSwitch(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString
	var rotateHits atomic.Int32

	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cookies":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"cookies": []proof.Cookie{
					{Name: "SAPISID", Value: "sap_conc", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSID", Value: "psid_conc", Domain: ".google.com", Path: "/"},
					{Name: "__Secure-1PSIDTS", Value: "ts_conc", Domain: ".google.com", Path: "/"},
				},
			})
		case "/proof":
			_ = json.NewEncoder(w).Encode(proof.Proof{
				Proof: "!conc-proof",
				Salt:  "0123456789abcdef0123456789abcdef",
				Text:  "hi",
			})
		}
	}))
	defer proofSrv.Close()

	doer := &stubGeminiDoer{
		fn: func(req *fhttp.Request) (*fhttp.Response, error) {
			u := req.URL.String()
			q := req.URL.Query()
			switch {
			case strings.Contains(u, "RotateCookies"):
				rotateHits.Add(1)
				return &fhttp.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("unexpected"))}, nil
			case strings.Contains(u, "/app"):
				return &fhttp.Response{
					StatusCode: 200,
					Header:     fhttp.Header{},
					Body:       io.NopCloser(strings.NewReader(`{"QrtxK":"0","d2zJAe":"AIzaC","PI9WOb":"SrvC","cfb2h":"boq_c","FdrFJe":"11","SNlM0e":"at_c"}`)),
				}, nil
			case strings.Contains(u, "/v1/processSession"):
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-C"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-C"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					pl := b64(encodeTestWebChannelPayload("c_conc", "r_conc", "rc_conc", "ok", "", "Aw_C", "", "56fdd199312815e2", "Helium", 2, false, nil))
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(1, pl))),
					}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			default:
				return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
			}
		},
	}

	pool := transport.NewPool(transport.PoolOptions{ClientConfig: transport.ClientConfig{CustomDoer: doer}, MaxSessions: 4})
	defer pool.Reset()

	ac := NewAccountClient("conc1", "SAPISID=sap_conc; __Secure-1PSID=psid_conc", filepath.Join(t.TempDir(), "conc1.json"), pool, cookies.NewRotator())
	ac.SetTransportOptions("webchannel", proofSrv.URL, "external")

	model := &ModelInfo{ModelID: "56fdd199312815e2", ModelName: "gemini-helium", ModelNumber: 1, Capacity: 2}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				switch (id + i) % 3 {
				case 0:
					_, _ = ac.StreamGenerateLive(context.Background(), "hi", StreamOptions{Model: model}, nil)
				case 1:
					_, _ = ac.RotateCookies(context.Background())
				case 2:
					ac.SetTransportOptions("webchannel", proofSrv.URL, "external")
				}
			}
		}(g)
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock in concurrent AccountClient operations")
	}
	if rotateHits.Load() != 0 {
		t.Fatalf("accounts.google.com/RotateCookies called %d times under ExternalCookieOwner", rotateHits.Load())
	}
}

func TestRunWebChannelTurnTerminateOnCancelledTurnContext(t *testing.T) {
	proofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(proof.Proof{Proof: "!p", Salt: "0123456789abcdef0123456789abcdef", Text: "hi"})
	}))
	defer proofSrv.Close()

	terminated := make(chan bool, 1)
	streamOpened := make(chan struct{})
	var openedOnce sync.Once

	sc, err := transport.NewStealthClient(transport.ClientConfig{
		CustomDoer: &wcStubDoer{
			fn: func(req *fhttp.Request) (*fhttp.Response, error) {
				q := req.URL.Query()
				switch {
				case q.Get("CVER") == "22":
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{"X-Http-Session-Id": []string{"GSID-TC"}},
						Body:       io.NopCloser(strings.NewReader(wrapWebChannelFrame(0, "c", "SID-TC"))),
					}, nil
				case q.Get("TYPE") == "xmlhttp":
					openedOnce.Do(func() { close(streamOpened) })
					return &fhttp.Response{
						StatusCode: 200,
						Header:     fhttp.Header{},
						Body:       io.NopCloser(&blockingBodyReader{ctx: req.Context()}),
					}, nil
				case q.Get("TYPE") == "terminate":
					terminated <- (req.Context().Err() == nil)
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				default:
					return &fhttp.Response{StatusCode: 200, Header: fhttp.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	turnCtx, cancel := context.WithCancel(context.Background())
	go func() {
		<-streamOpened
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()

	_, err = runWebChannelTurn(turnCtx, WebChannelTurnParams{
		StealthClient: sc,
		ProofClient:   proof.NewClient(proofSrv.URL),
		CookieHeader:  "SAPISID=test",
		Prompt:        "hi",
	}, nil)
	var ue *transport.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 499 || ue.Code != "client_cancelled" {
		t.Fatalf("expected 499 client_cancelled, got %v", err)
	}
	select {
	case ok := <-terminated:
		if !ok {
			t.Fatal("TYPE=terminate did not run with uncancelled context")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for TYPE=terminate after turn cancellation")
	}
}
