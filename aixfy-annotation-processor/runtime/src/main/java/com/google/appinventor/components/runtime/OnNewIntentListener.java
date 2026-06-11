// Copyright 2008 Google Inc. All Rights Reserved.

// This file has been modified by RiadDeveloper to add support for extensions
// built with AIXFY build tool (https://github.com/RiadDeveloper/aixfy-cli-go)

package com.google.appinventor.components.runtime;

import android.content.Intent;

/**
 * Listener for distributing the Activity onStop() method to interested components.
 *
 * @author markf@google.com (Mark Friedman)
 */

public interface OnNewIntentListener {
  public void onNewIntent(Intent intent);
}
