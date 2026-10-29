/* Regression test for per-title local resume cleanup. Run: node client/tools/test-resume.js. */
'use strict';

var fs = require('fs');
var path = require('path');
var vm = require('vm');
var values = {};
var context = {
  window: {
    localStorage: {
      getItem: function (key) { return Object.prototype.hasOwnProperty.call(values, key) ? values[key] : null; },
      setItem: function (key, value) { values[key] = String(value); },
      removeItem: function (key) { delete values[key]; }
    }
  },
  Date: Date,
  Math: Math,
  JSON: JSON,
  Object: Object,
  Array: Array,
  String: String,
  Number: Number
};
vm.runInNewContext(fs.readFileSync(path.join(__dirname, '..', 'js', 'store.js'), 'utf8'), context);
var store = context.window.ORC.store;
store.setResume('movie-one', 100, 1000);
store.setResume('movie-two', 200, 1200);
store.clearResume('movie-one');
if (store.resume('movie-one') !== null) { throw new Error('completed title still has a resume entry'); }
if (!store.resume('movie-two') || store.resume('movie-two').pos !== 200) {
  throw new Error('clearing one title removed another title resume entry');
}
store.clearResume();
if (store.resume('movie-two') !== null) { throw new Error('clearResume() without id should clear all entries'); }
console.log('resume cleanup: per-title removal and explicit full clear passed');
