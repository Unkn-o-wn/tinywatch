/* health_check — progressive enhancement only. Pages work without this file. */
(function () {
  'use strict';

  // 1. Confirmation: <form data-confirm="..."> (submit) or <button data-confirm="..."> (click).
  document.addEventListener('submit', function (e) {
    var msg = e.target.getAttribute && e.target.getAttribute('data-confirm');
    if (msg && !window.confirm(msg)) e.preventDefault();
  });
  document.addEventListener('click', function (e) {
    var el = e.target.closest ? e.target.closest('button[data-confirm], a[data-confirm]') : null;
    if (!el || el.form && el.form.hasAttribute('data-confirm')) return;
    if (!window.confirm(el.getAttribute('data-confirm'))) e.preventDefault();
  });

  // 2. Field-group toggling. <form data-groups="channel|target"> with
  //    <select name="type"> (+ <select name="provider"> for channels).
  //    Elements with data-group="..." are hidden unless active; hidden inputs are still submitted
  //    and the server reads only the active group.
  //    Target groups equal the type: http, tcp (no fields), icmp, tls.
  //    Channel groups: telegram, email, webhook, log, viber_bot, viber_turbosms, sms_turbosms, sms_twilio.
  //    Provider <option data-types="viber sms"> are filtered by the selected type.
  function channelGroup(type, provider) {
    if (type === 'viber' || type === 'sms') return provider ? type + '_' + provider : null;
    return type;
  }
  function setup(form) {
    var type = form.querySelector('select[name="type"]');
    if (!type) return;
    var provider = form.querySelector('select[name="provider"]');
    var rows = form.querySelectorAll('[data-group]');
    var isChannel = form.getAttribute('data-groups') === 'channel';
    function update() {
      var hasProv = isChannel && provider && (type.value === 'viber' || type.value === 'sms');
      if (provider) {
        var row = provider.closest('[data-provider-row]') || provider;
        row.hidden = !hasProv;
        var first = null;
        Array.prototype.forEach.call(provider.options, function (o) {
          var ok = !o.getAttribute('data-types') || o.getAttribute('data-types').split(' ').indexOf(type.value) >= 0;
          o.hidden = o.disabled = !ok;
          if (ok && !first) first = o;
        });
        if (provider.selectedOptions[0] && provider.selectedOptions[0].disabled && first) provider.value = first.value;
      }
      var active = isChannel ? channelGroup(type.value, hasProv ? provider.value : '') : type.value;
      Array.prototype.forEach.call(rows, function (el) {
        el.hidden = el.getAttribute('data-group') !== active;
      });
    }
    type.addEventListener('change', update);
    if (provider) provider.addEventListener('change', update);
    update();
  }
  Array.prototype.forEach.call(document.querySelectorAll('form[data-groups]'), setup);
})();
