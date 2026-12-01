// SPDX-License-Identifier: MIT
// DMRHub plugin SDK
// Copyright (C) 2023-2026 Jacob McSwain
//
// Use of this source code is governed by the MIT license in sdk/LICENSE
// and proto/LICENSE.
//
// The source code is available at <https://github.com/USA-RedDragon/DMRHub>

// Package locationlink holds the key to the messages of the plugin SDK that
// only the built-in Locator may send. A package inside internal can be
// imported only by code inside DMRHub, so that no other plugin can make the
// key that those messages ask for.
package locationlink

// Grant is the key of the location subscription messages.
type Grant struct{}
