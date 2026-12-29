'use strict';

module.exports = {
  cdn: process.env.ASSETS_CDN || '',
  // Set to 1 to load jQuery Migrate while debugging old pages.
  jqueryMigrate: process.env.JQUERY_MIGRATE === '1',
};
