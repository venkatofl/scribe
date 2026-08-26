const express = require('express');

const app = express();
const router = express.Router();

router.get('/', (req, res) => {
  const { page, limit } = req.query;
  res.status(200).json({ page, limit, users: [] });
});

router.get('/:userId', (req, res) => {
  if (!req.params.userId) {
    return res.status(404).json({ error: 'not found' });
  }
  res.status(200).json({ id: req.params.userId });
});

router.post('/', (req, res) => {
  const { email, name } = req.body;
  if (!email) {
    return res.status(400).json({ error: 'email required' });
  }
  res.status(201).json({ email, name });
});

router.patch('/:userId', (req, res) => {
  const role = req.body.role;
  res.status(200).json({ id: req.params.userId, role });
});

app.get('/health', (req, res) => {
  res.status(200).send('ok');
});

app.use('/api/users', router);

module.exports = app;
