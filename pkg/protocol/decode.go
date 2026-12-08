/*
 * JuiceFS, Copyright 2026 Juicedata, Inc.
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Decode accepts exactly one bounded JSON object, including trailing whitespace.
//
// CONTRACT: encoding/json.Decoder.Decode accepts the caller's destination pointer.
func Decode(reader io.Reader, value any, maximum int) error {
	data, err := io.ReadAll(io.LimitReader(reader, int64(maximum)+1))
	if err != nil || len(data) > maximum {
		return fmt.Errorf("expected one bounded JSON request")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("invalid JSON request")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected one bounded JSON request")
	}
	return nil
}
