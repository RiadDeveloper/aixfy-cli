// -*- mode: java; c-basic-offset: 2; -*-
// Copyright 2011-2015 MIT, All rights reserved
// Released under the Apache License, Version 2.0
// http://www.apache.org/licenses/LICENSE-2.0

// This file has been modified by RiadDeveloper to add support for extensions
// built with AIXFY build tool (https://github.com/RiadDeveloper/aixfy-cli-go)

package com.google.appinventor.components.runtime;

import android.view.MenuItem;

/**
 * Listener for distributing the Activity onOptionsItemSelected() method to interested
 * components.
 *
 * @author lizlooney@google.com (Liz Looney)
 */
public interface OnOptionsItemSelectedListener {
  public boolean onOptionsItemSelected(MenuItem item);
}
