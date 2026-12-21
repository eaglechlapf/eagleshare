receiver = {
  path: `${location.pathname}/files`,
  onDone(job, { remaining }) {
    job.bar.remove();
    job.button.remove();
    job.row.classList.add('sent');
    job.meta.textContent = `${formatSize(job.file.size)} · ${t('Sent')}`;
    if ($('remaining')) $('remaining').textContent = count(remaining, '{n} more file possible', '{n} more files possible');
    if (remaining === 0) {
      $('drop').hidden = true;
      if ($('limits')) $('limits').hidden = true;
      $('note').textContent = t('This link does not accept any more files.');
    }
  },
};
