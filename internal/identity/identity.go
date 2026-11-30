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

// Package identity verifies shared SSH principals independently of file grants.
package identity

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"strings"

	"golang.org/x/crypto/ssh"
)

var Name = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

type User struct {
	PublicKeys []string
	Projects   map[string][]string
}

type Principal struct{ User, Project string }

func Authorize(users map[string]User, login string, key ssh.PublicKey) (Principal, error) {
	name, project, selected := strings.Cut(login, "+")
	if !Name.MatchString(name) || (selected && !Name.MatchString(project)) {
		return Principal{}, os.ErrPermission
	}
	user, ok := users[name]
	if !ok || (selected && len(user.Projects[project]) == 0) {
		return Principal{}, os.ErrPermission
	}
	for _, line := range user.PublicKeys {
		approved, err := ParsePublicKey(line)
		if err == nil && bytes.Equal(approved.Marshal(), key.Marshal()) {
			return Principal{User: name, Project: project}, nil
		}
	}
	return Principal{}, os.ErrPermission
}

func ParsePublicKey(line string) (ssh.PublicKey, error) {
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, err
	}
	if len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("expected one public key without options")
	}
	if _, ok := key.(*ssh.Certificate); ok {
		return nil, fmt.Errorf("SSH certificates are not supported yet")
	}
	return key, nil
}
